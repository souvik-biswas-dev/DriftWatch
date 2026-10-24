// Package gemini is a minimal client for the Gemini generateContent REST API.
// It is optional: with no API key the server uses rule-based analysis instead.
//
// Responses are requested as JSON with a response schema and then validated
// into a Go struct, so a malformed model answer is rejected (and retried once)
// rather than stored.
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

const endpointTmpl = "https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent"

// Client calls Gemini. A Client with no key reports Enabled() == false.
type Client struct {
	key        string
	endpoint   string
	hc         *http.Client
	retryDelay time.Duration
}

// New builds a client. baseOverride (tests) replaces the full endpoint URL.
func New(apiKey, modelName, baseOverride string) *Client {
	if modelName == "" {
		modelName = "gemini-2.5-flash"
	}
	ep := baseOverride
	if ep == "" {
		ep = fmt.Sprintf(endpointTmpl, modelName)
	}
	return &Client{key: apiKey, endpoint: ep, hc: &http.Client{Timeout: 30 * time.Second}, retryDelay: 2 * time.Second}
}

// Enabled reports whether an API key is configured.
func (c *Client) Enabled() bool { return c != nil && c.key != "" }

type httpError struct {
	status int
	body   string
}

func (e *httpError) Error() string { return fmt.Sprintf("gemini HTTP %d: %s", e.status, e.body) }

// Analyze asks the model to assess the drifts. It retries once on transient
// failures (network, 429, 5xx, unparsable output).
func (c *Client) Analyze(ctx context.Context, drifts []model.Drift) (*model.Analysis, error) {
	if !c.Enabled() {
		return nil, errors.New("gemini: no API key configured")
	}
	prompt := BuildPrompt(drifts)

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			slog.Warn("gemini: retrying", "error", lastErr)
			select {
			case <-time.After(c.retryDelay):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		a, err := c.callOnce(ctx, prompt, drifts)
		if err == nil {
			return a, nil
		}
		lastErr = err
		var he *httpError
		if errors.As(err, &he) && he.status >= 400 && he.status < 500 && he.status != 429 {
			break // our request is wrong; retrying won't help
		}
	}
	return nil, fmt.Errorf("gemini: analyze failed: %w", lastErr)
}

func (c *Client) callOnce(ctx context.Context, prompt string, drifts []model.Drift) (*model.Analysis, error) {
	reqBody, _ := json.Marshal(map[string]any{
		"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": prompt}}}},
		"generationConfig": map[string]any{
			"responseMimeType": "application/json",
			"responseSchema":   responseSchema,
			"temperature":      0.2,
		},
	})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", c.key) // header, not ?key=, so it never lands in logs

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, &httpError{resp.StatusCode, truncate(string(body), 300)}
	}
	return parseResponse(body, drifts)
}

// parseResponse extracts and validates the model's JSON answer.
func parseResponse(body []byte, drifts []model.Drift) (*model.Analysis, error) {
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
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if len(env.Candidates) == 0 || len(env.Candidates[0].Content.Parts) == 0 {
		return nil, errors.New("gemini returned no candidates")
	}

	dec := json.NewDecoder(strings.NewReader(StripFences(env.Candidates[0].Content.Parts[0].Text)))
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

// responseSchema constrains Gemini's output (OpenAPI-subset schema).
var responseSchema = map[string]any{
	"type": "OBJECT",
	"properties": map[string]any{
		"severity":    map[string]any{"type": "STRING", "enum": []string{"critical", "warning", "info"}},
		"summary":     map[string]any{"type": "STRING"},
		"fixCommand":  map[string]any{"type": "STRING"},
		"explanation": map[string]any{"type": "STRING"},
		"driftBreakdown": map[string]any{
			"type": "ARRAY",
			"items": map[string]any{
				"type": "OBJECT",
				"properties": map[string]any{
					"containerName": map[string]any{"type": "STRING"},
					"driftType":     map[string]any{"type": "STRING"},
					"fixStep":       map[string]any{"type": "STRING"},
				},
				"required": []string{"containerName", "driftType", "fixStep"},
			},
		},
	},
	"required": []string{"severity", "summary", "fixCommand", "explanation", "driftBreakdown"},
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
