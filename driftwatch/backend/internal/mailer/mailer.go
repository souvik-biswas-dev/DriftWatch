// Package mailer sends transactional email through Brevo's HTTPS API.
//
// HTTPS (port 443) is used on purpose: free hosts such as Render block outbound
// SMTP (ports 25/465/587), so an SMTP client would silently time out there.
package mailer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"
	"time"
)

const brevoEndpoint = "https://api.brevo.com/v3/smtp/email"

// Message is one outgoing email.
type Message struct {
	To, ToName string
	Subject    string
	HTML, Text string
	Tags       []string
}

// Options configures a Client.
type Options struct {
	APIKey   string
	From     string // sender address; must be a verified sender in Brevo
	FromName string
	Endpoint string // override for tests
}

// Client talks to Brevo. A client with no key or sender reports Enabled() == false.
type Client struct {
	key, from, fromName, endpoint string
	hc                            *http.Client
	retryDelay                    time.Duration
}

// New builds a client.
func New(o Options) *Client {
	if o.Endpoint == "" {
		o.Endpoint = brevoEndpoint
	}
	if o.FromName == "" {
		o.FromName = "DriftWatch"
	}
	return &Client{
		key: o.APIKey, from: o.From, fromName: o.FromName, endpoint: o.Endpoint,
		hc: &http.Client{Timeout: 15 * time.Second}, retryDelay: 2 * time.Second,
	}
}

// Enabled reports whether email can be sent.
func (c *Client) Enabled() bool { return c != nil && c.key != "" && c.from != "" }

type apiError struct {
	status int
	body   string
}

func (e *apiError) Error() string { return fmt.Sprintf("brevo HTTP %d: %s", e.status, e.body) }

// Send delivers one message, retrying once on transient failures (network,
// 429, 5xx). Client errors (bad key, unverified sender) are returned at once.
func (c *Client) Send(ctx context.Context, m Message) error {
	if !c.Enabled() {
		return errors.New("mailer: not configured (BREVO_API_KEY / EMAIL_FROM)")
	}
	if _, err := mail.ParseAddress(m.To); err != nil || strings.ContainsAny(m.To, "\r\n") {
		return fmt.Errorf("mailer: invalid recipient %q", m.To)
	}
	if strings.TrimSpace(m.Subject) == "" || (m.HTML == "" && m.Text == "") {
		return errors.New("mailer: subject and body are required")
	}

	body, _ := json.Marshal(map[string]any{
		"sender":      map[string]string{"name": c.fromName, "email": c.from},
		"to":          []map[string]string{{"email": m.To, "name": m.ToName}},
		"subject":     oneLine(m.Subject),
		"htmlContent": m.HTML,
		"textContent": m.Text,
		"tags":        m.Tags,
	})

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			slog.Warn("mailer: retrying", "error", lastErr)
			select {
			case <-time.After(c.retryDelay):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		lastErr = c.post(ctx, body)
		if lastErr == nil {
			return nil
		}
		var ae *apiError
		if errors.As(lastErr, &ae) && ae.status >= 400 && ae.status < 500 && ae.status != 429 {
			break
		}
	}
	return lastErr
}

func (c *Client) post(ctx context.Context, body []byte) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	req.Header.Set("api-key", c.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 400))
	return &apiError{resp.StatusCode, strings.TrimSpace(string(b))}
}

// oneLine strips line breaks so a subject can never be split into extra headers.
func oneLine(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
	return strings.TrimSpace(s)
}
