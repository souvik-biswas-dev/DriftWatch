// Package gemini is a minimal client for the Gemini API. It is optional: with no
// API key the server uses rule-based analysis instead.
//
// Two wire formats are supported:
//
//   - "interactions" (default): POST /v1beta/interactions, the API Google
//     recommends for new development (response_format + JSON Schema, answer in
//     the model_output step).
//   - "generatecontent": POST /v1beta/models/{model}:generateContent, which
//     Google documents as still fully supported.
//
// Model answers are requested as schema-constrained JSON and then validated
// into a Go struct, so a malformed answer is rejected (and retried once)
// rather than stored. If the primary model fails, an optional fallback model
// is tried before giving up.
package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

const (
	interactionsURL    = "https://generativelanguage.googleapis.com/v1beta/interactions"
	generateContentFmt = "https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent"
	// interactionsRevision pins the Interactions API revision (as in Google's REST examples).
	interactionsRevision = "2026-05-20"

	// APIInteractions and APIGenerateContent select the wire format.
	APIInteractions    = "interactions"
	APIGenerateContent = "generatecontent"

	// DefaultModel is the flagship model on the free tier; DefaultFallback is
	// Google's documented replacement for the retired gemini-2.5-flash.
	DefaultModel    = "gemini-4-hydrogen"
	DefaultFallback = "gemini-3.5-flash-lite"
)

// Options configures a Client.
type Options struct {
	APIKey        string
	Model         string // default DefaultModel
	FallbackModel string // tried if Model fails; empty or equal to Model disables
	API           string // APIInteractions (default) or APIGenerateContent
	// EndpointOverride replaces the full request URL (tests only).
	EndpointOverride string
}

// Client calls Gemini. A Client with no key reports Enabled() == false.
type Client struct {
	key        string
	models     []string
	api        string
	override   string
	hc         *http.Client
	retryDelay time.Duration
}

// New builds a client.
func New(o Options) *Client {
	if o.Model == "" {
		o.Model = DefaultModel
	}
	if o.API != APIGenerateContent {
		o.API = APIInteractions
	}
	models := []string{o.Model}
	if o.FallbackModel != "" && o.FallbackModel != o.Model {
		models = append(models, o.FallbackModel)
	}
	return &Client{
		key: o.APIKey, models: models, api: o.API, override: o.EndpointOverride,
		hc: &http.Client{Timeout: 45 * time.Second}, retryDelay: 2 * time.Second,
	}
}

// Enabled reports whether an API key is configured.
func (c *Client) Enabled() bool { return c != nil && c.key != "" }

type httpError struct {
	status int
	body   string
}

func (e *httpError) Error() string { return fmt.Sprintf("gemini HTTP %d: %s", e.status, e.body) }

// Analyze asks the model to assess the drifts. For each configured model it
// retries once on transient failures (network, 429, 5xx, unparsable output);
// if the model still fails, the next one (the fallback) is tried.
func (c *Client) Analyze(ctx context.Context, drifts []model.Drift) (*model.Analysis, error) {
	if !c.Enabled() {
		return nil, errors.New("gemini: no API key configured")
	}
	prompt := BuildPrompt(drifts)

	var lastErr error
	for i, m := range c.models {
		a, err := c.tryModel(ctx, m, prompt, drifts)
		if err == nil {
			return a, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
		if i+1 < len(c.models) {
			slog.Warn("gemini: model failed, trying fallback", "model", m, "fallback", c.models[i+1], "error", err)
		}
	}
	return nil, fmt.Errorf("gemini: analyze failed: %w", lastErr)
}

func (c *Client) tryModel(ctx context.Context, modelName, prompt string, drifts []model.Drift) (*model.Analysis, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			slog.Warn("gemini: retrying", "model", modelName, "error", lastErr)
			select {
			case <-time.After(c.retryDelay):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		a, err := c.callOnce(ctx, modelName, prompt, drifts)
		if err == nil {
			return a, nil
		}
		lastErr = err
		var he *httpError
		if errors.As(err, &he) && he.status >= 400 && he.status < 500 && he.status != 429 {
			break // our request or the model name is wrong; retrying won't help
		}
	}
	return nil, lastErr
}

func (c *Client) callOnce(ctx context.Context, modelName, prompt string, drifts []model.Drift) (*model.Analysis, error) {
	url, body := c.buildRequest(modelName, prompt)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", c.key) // header, not ?key=, so it never lands in logs
	if c.api == APIInteractions {
		req.Header.Set("Api-Revision", interactionsRevision)
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, &httpError{resp.StatusCode, truncate(string(raw), 300)}
	}

	var text string
	if c.api == APIInteractions {
		text, err = extractInteractionText(raw)
	} else {
		text, err = extractGenerateContentText(raw)
	}
	if err != nil {
		return nil, err
	}
	return parseAnalysis(text, drifts)
}

func (c *Client) buildRequest(modelName, prompt string) (string, []byte) {
	if c.api == APIInteractions {
		url := interactionsURL
		if c.override != "" {
			url = c.override
		}
		b, _ := json.Marshal(map[string]any{
			"model": modelName,
			"input": prompt,
			// Don't keep our (redacted) drift data in Google's interaction history.
			"store": false,
			"response_format": map[string]any{
				"type": "text", "mime_type": "application/json", "schema": jsonSchema,
			},
		})
		return url, b
	}
	url := fmt.Sprintf(generateContentFmt, modelName)
	if c.override != "" {
		url = c.override
	}
	b, _ := json.Marshal(map[string]any{
		"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": prompt}}}},
		"generationConfig": map[string]any{
			"responseMimeType": "application/json",
			"responseSchema":   toOpenAPI(jsonSchema),
			"temperature":      0.2,
		},
	})
	return url, b
}

// extractInteractionText returns the model's answer from an Interactions API
// response: the text content of the last model_output step.
func extractInteractionText(body []byte) (string, error) {
	var env struct {
		Status     string `json:"status"`
		OutputText string `json:"output_text"`
		Steps      []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return "", fmt.Errorf("decode response: %w", err)
	}
	if env.Status == "failed" || env.Status == "cancelled" {
		return "", fmt.Errorf("interaction %s", env.Status)
	}
	for i := len(env.Steps) - 1; i >= 0; i-- {
		if env.Steps[i].Type != "model_output" {
			continue
		}
		var sb strings.Builder
		for _, c := range env.Steps[i].Content {
			if c.Type == "text" {
				sb.WriteString(c.Text)
			}
		}
		if sb.Len() > 0 {
			return sb.String(), nil
		}
	}
	if env.OutputText != "" {
		return env.OutputText, nil
	}
	return "", errors.New("gemini returned no model output")
}

// extractGenerateContentText returns the text of the first candidate.
func extractGenerateContentText(body []byte) (string, error) {
	var env struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return "", fmt.Errorf("decode response: %w", err)
	}
	if len(env.Candidates) == 0 || len(env.Candidates[0].Content.Parts) == 0 {
		return "", errors.New("gemini returned no candidates")
	}
	return env.Candidates[0].Content.Parts[0].Text, nil
}

// parseAnalysis validates the model's JSON answer.
func parseAnalysis(text string, drifts []model.Drift) (*model.Analysis, error) {
	dec := json.NewDecoder(strings.NewReader(StripFences(text)))
	var a model.Analysis
	if err := dec.Decode(&a); err != nil {
		return nil, fmt.Errorf("parse model JSON: %w", err)
	}

	a.Summary = truncate(strings.TrimSpace(a.Summary), 600)
	a.Explanation = truncate(strings.TrimSpace(a.Explanation), 1200)
	a.FixCommand = truncate(firstLine(a.FixCommand), 400)
	if a.Summary == "" || a.FixCommand == "" {
		return nil, errors.New("gemini returned incomplete analysis")
	}
	a.Severity = strings.ToLower(strings.TrimSpace(a.Severity))
	if model.SeverityRank(a.Severity) == 0 {
		a.Severity = maxSeverity(drifts)
	}
	for i := range a.DriftBreakdown {
		a.DriftBreakdown[i].FixStep = truncate(firstLine(a.DriftBreakdown[i].FixStep), 400)
	}
	a.AI = true
	return &a, nil
}

// StripFences removes a ```json fence some models add despite instructions.
func StripFences(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	return strings.TrimSpace(s)
}

// BuildPrompt renders the drifts (already redacted) into the analysis prompt.
func BuildPrompt(drifts []model.Drift) string {
	pretty, _ := json.MarshalIndent(drifts, "", "  ")
	return `You are an infrastructure reliability agent analyzing Docker container drift.

The following JSON array contains drift events detected between the live runtime
state of a Docker host and the declared docker-compose.yml configuration in git.
Secret values are redacted as "<redacted>".

` + string(pretty) + `

Respond with a single JSON object with these fields:
- severity: "critical", "warning" or "info" - the highest severity across all drifts.
- summary: 1-2 sentence human-readable summary of what changed.
- fixCommand: ONE shell command that fixes the most critical drift (e.g. "docker compose up -d --build api").
- explanation: technical explanation of the most likely root cause.
- driftBreakdown: exactly one entry per input drift, matched by containerName and driftType,
  each with a specific "fixStep".

Respond with ONLY the JSON object.`
}

// jsonSchema is the standard JSON Schema for the answer (Interactions API).
var jsonSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"severity":    map[string]any{"type": "string", "enum": []string{"critical", "warning", "info"}},
		"summary":     map[string]any{"type": "string"},
		"fixCommand":  map[string]any{"type": "string"},
		"explanation": map[string]any{"type": "string"},
		"driftBreakdown": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"containerName": map[string]any{"type": "string"},
					"driftType":     map[string]any{"type": "string"},
					"fixStep":       map[string]any{"type": "string"},
				},
				"required": []string{"containerName", "driftType", "fixStep"},
			},
		},
	},
	"required": []string{"severity", "summary", "fixCommand", "explanation", "driftBreakdown"},
}

// toOpenAPI converts the lowercase JSON Schema to the upper-case type names
// the generateContent responseSchema field uses ("object" -> "OBJECT").
func toOpenAPI(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if k == "type" {
				if s, ok := val.(string); ok {
					out[k] = strings.ToUpper(s)
					continue
				}
			}
			out[k] = toOpenAPI(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = toOpenAPI(e)
		}
		return out
	}
	return v
}

func maxSeverity(ds []model.Drift) string {
	best := model.SevInfo
	for _, d := range ds {
		if model.SeverityRank(d.Severity) > model.SeverityRank(best) {
			best = d.Severity
		}
	}
	return best
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
