// Package discord posts drift alerts to a per-project Discord webhook.
package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

// Client sends webhook messages. fallback is the operator-wide URL used when a
// project has none; an empty effective URL is a silent no-op.
type Client struct {
	hc       *http.Client
	fallback string
}

// New builds a client.
func New(fallbackURL string) *Client {
	return &Client{hc: &http.Client{Timeout: 10 * time.Second}, fallback: fallbackURL}
}

var allowedHosts = map[string]bool{
	"discord.com": true, "discordapp.com": true, "canary.discord.com": true, "ptb.discord.com": true,
}

// ValidateWebhookURL rejects anything that is not a real Discord webhook URL.
// Users supply this URL and the server POSTs to it, so accepting arbitrary
// hosts would be a server-side request forgery hole.
func ValidateWebhookURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || !allowedHosts[strings.ToLower(u.Hostname())] ||
		!strings.HasPrefix(u.Path, "/api/webhooks/") {
		return errors.New("must be an https://discord.com/api/webhooks/... URL")
	}
	return nil
}

type field struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline,omitempty"`
}

type embed struct {
	Title  string  `json:"title"`
	Color  int     `json:"color"`
	Fields []field `json:"fields"`
	Footer struct {
		Text string `json:"text"`
	} `json:"footer"`
	Timestamp string `json:"timestamp"`
}

// ColorFor maps a severity to a Discord embed color.
func ColorFor(sev string) int {
	switch sev {
	case model.SevCritical:
		return 15158332 // red
	case model.SevWarning:
		return 16776960 // yellow
	}
	return 3447003 // blue
}

// SendDriftAlert posts an alert for newly detected drifts. totalOpen is the
// number of drifts currently open for the project.
func (c *Client) SendDriftAlert(ctx context.Context, webhookURL, project string, a *model.Analysis, fresh []model.Drift, totalOpen int) error {
	if webhookURL == "" {
		webhookURL = c.fallback
	}
	if webhookURL == "" {
		return nil
	}
	if a == nil {
		return errors.New("discord: nil analysis")
	}

	containers := map[string]bool{}
	var lines []string
	for i, d := range fresh {
		containers[d.Container] = true
		if i < 8 {
			lines = append(lines, "• "+describe(d))
		}
	}
	if len(fresh) > 8 {
		lines = append(lines, fmt.Sprintf("…and %d more", len(fresh)-8))
	}

	now := time.Now().UTC().Format(time.RFC3339)
	e := embed{
		Title:     clip("⚠️ Drift detected — "+project, 256),
		Color:     ColorFor(a.Severity),
		Timestamp: now,
		Fields: []field{
			{Name: "Severity", Value: a.Severity, Inline: true},
			{Name: "New / open", Value: fmt.Sprintf("%d / %d", len(fresh), totalOpen), Inline: true},
			{Name: "Containers", Value: fmt.Sprint(len(containers)), Inline: true},
			{Name: "What changed", Value: clip(strings.Join(lines, "\n"), 1024)},
			{Name: "Summary", Value: clip(a.Summary, 1024)},
			{Name: "Fix command", Value: clip("```bash\n"+clip(a.FixCommand, 900)+"\n```", 1024)},
		},
	}
	if a.Explanation != "" {
		e.Fields = append(e.Fields, field{Name: "Explanation", Value: clip(a.Explanation, 1024)})
	}
	src := "rule-based"
	if a.AI {
		src = "AI-assisted"
	}
	e.Footer.Text = "DriftWatch • " + src + " • " + now

	body, _ := json.Marshal(map[string]any{"embeds": []embed{e}})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("discord webhook: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("discord webhook returned %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

func describe(d model.Drift) string {
	switch d.Type {
	case model.TypeMissing:
		return fmt.Sprintf("`%s` missing (%s) — declared %s", d.Container, d.Live, d.Declared)
	case model.TypeExtra:
		return fmt.Sprintf("`%s` running but not in compose (%s)", d.Container, d.Live)
	case model.TypeImageStale:
		return fmt.Sprintf("`%s` image %s → declared %s", d.Container, d.Live, d.Declared)
	case model.TypeEnvMismatch:
		return fmt.Sprintf("`%s` env: live `%s`, declared `%s`", d.Container, d.Live, d.Declared)
	case model.TypePortChanged:
		return fmt.Sprintf("`%s` ports: live `%s`, declared `%s`", d.Container, d.Live, d.Declared)
	}
	return d.Container + " " + d.Type
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
