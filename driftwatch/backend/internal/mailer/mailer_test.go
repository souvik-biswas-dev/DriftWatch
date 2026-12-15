package mailer

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

func client(url string) *Client {
	c := New(Options{APIKey: "key-123", From: "alerts@example.com", FromName: "DriftWatch", Endpoint: url})
	c.retryDelay = time.Millisecond
	return c
}

var msg = Message{To: "me@example.com", ToName: "Me", Subject: "hello", HTML: "<b>hi</b>", Text: "hi", Tags: []string{"t"}}

func TestSendRequestShape(t *testing.T) {
	var gotKey, gotCT string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotCT = r.Header.Get("api-key"), r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"messageId":"<x@y>"}`))
	}))
	defer srv.Close()

	if err := client(srv.URL).Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if gotKey != "key-123" || gotCT != "application/json" {
		t.Errorf("headers: %q %q", gotKey, gotCT)
	}
	sender, _ := body["sender"].(map[string]any)
	to, _ := body["to"].([]any)
	if sender["email"] != "alerts@example.com" || sender["name"] != "DriftWatch" || len(to) != 1 ||
		to[0].(map[string]any)["email"] != "me@example.com" {
		t.Errorf("sender/to: %v", body)
	}
	if body["subject"] != "hello" || body["htmlContent"] != "<b>hi</b>" || body["textContent"] != "hi" {
		t.Errorf("content: %v", body)
	}
}

func TestRetriesTransientButNotClientErrors(t *testing.T) {
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) == 1 {
			http.Error(w, "busy", 503)
			return
		}
		w.WriteHeader(201)
	}))
	if err := client(srv.URL).Send(context.Background(), msg); err != nil || n != 2 {
		t.Fatalf("503 then 201: err=%v calls=%d", err, n)
	}
	srv.Close()

	n = 0
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		http.Error(w, `{"code":"unauthorized","message":"Key not found"}`, 401)
	}))
	defer srv.Close()
	err := client(srv.URL).Send(context.Background(), msg)
	if err == nil || n != 1 || !strings.Contains(err.Error(), "Key not found") {
		t.Fatalf("401 must fail immediately and surface Brevo's message: err=%v calls=%d", err, n)
	}
}

func TestValidation(t *testing.T) {
	c := client("http://127.0.0.1:1")
	for _, bad := range []string{"", "not-an-email", "a@b.co\r\nBcc: evil@x.com"} {
		m := msg
		m.To = bad
		if err := c.Send(context.Background(), m); err == nil || !strings.Contains(err.Error(), "invalid recipient") {
			t.Errorf("recipient %q must be rejected before any network call: %v", bad, err)
		}
	}
	m := msg
	m.Subject = " "
	if err := c.Send(context.Background(), m); err == nil {
		t.Error("empty subject must be rejected")
	}
	if New(Options{}).Enabled() || New(Options{APIKey: "k"}).Enabled() || !New(Options{APIKey: "k", From: "a@b.co"}).Enabled() {
		t.Error("enabled needs both key and sender")
	}
	if err := New(Options{}).Send(context.Background(), msg); err == nil {
		t.Error("disabled client must error")
	}
}

func TestSubjectCannotBeSplit(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		w.WriteHeader(201)
	}))
	defer srv.Close()
	m := msg
	m.Subject = "line1\r\nBcc: evil@x.com"
	if err := client(srv.URL).Send(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if s := body["subject"].(string); strings.ContainsAny(s, "\r\n") {
		t.Errorf("subject kept a line break: %q", s)
	}
}

func TestDriftAlertTemplate(t *testing.T) {
	fresh := []model.Drift{
		{Type: model.TypeMissing, Container: `<script>alert(1)</script>`, Live: "not running", Declared: "redis:7", Severity: model.SevCritical},
		{Type: model.TypeEnvMismatch, Container: "web", Subject: "DB_PASSWORD", Live: "DB_PASSWORD=<redacted>", Declared: "DB_PASSWORD=<redacted>", Severity: model.SevCritical},
	}
	for i := 0; i < 12; i++ {
		fresh = append(fresh, model.Drift{Type: model.TypeExtra, Container: "c", Live: "img", Severity: model.SevInfo})
	}
	m := DriftAlert(AlertData{
		Project: "Shop\r\nBcc: x", DashboardURL: "https://app.example.com/dashboard/1",
		Analysis: &model.Analysis{Severity: model.SevCritical, Summary: "2 broke", FixCommand: "docker compose up -d <svc>"},
		Fresh:    fresh, TotalOpen: 14,
	})
	if strings.ContainsAny(m.Subject, "\r\n") || !strings.Contains(m.Subject, "critical") || !strings.Contains(m.Subject, "(14 new)") {
		t.Errorf("subject: %q", m.Subject)
	}
	if strings.Contains(m.HTML, "<script>") || !strings.Contains(m.HTML, "&lt;script&gt;") {
		t.Error("HTML body must escape container names")
	}
	if !strings.Contains(m.HTML, "docker compose up -d &lt;svc&gt;") || !strings.Contains(m.HTML, "https://app.example.com/dashboard/1") {
		t.Error("fix command (escaped) and dashboard link must be present")
	}
	if !strings.Contains(m.Text, "...and 4 more") || !strings.Contains(m.HTML, "and 4 more") {
		t.Errorf("long lists must be truncated with a count:\n%s", m.Text)
	}
	if strings.Count(m.Text, "  - [") != maxListed {
		t.Errorf("text lists %d items", strings.Count(m.Text, "  - ["))
	}
}

func TestOtherTemplates(t *testing.T) {
	m := AgentOffline("Shop <b>", "https://x/p", 7*time.Minute)
	if !strings.Contains(m.Subject, "agent offline") || !strings.Contains(m.Text, "7 minutes") || strings.Contains(m.HTML, "<b>") && !strings.Contains(m.HTML, "&lt;b&gt;") {
		t.Errorf("%+v", m)
	}
	if tm := TestEmail("P&Q"); !strings.Contains(tm.HTML, "P&amp;Q") || tm.Subject == "" {
		t.Errorf("%+v", tm)
	}
}
