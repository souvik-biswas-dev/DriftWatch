package gemini

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

var sample = []model.Drift{{Type: model.TypeMissing, Container: "web", Declared: "nginx", Severity: model.SevCritical}}

func geminiBody(text string) string {
	b := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(text)
	return `{"candidates":[{"content":{"parts":[{"text":"` + b + `"}]}}]}`
}

const goodJSON = `{"severity":"critical","summary":"web is down","fixCommand":"docker compose up -d web","explanation":"crashed","driftBreakdown":[{"containerName":"web","driftType":"missing_container","fixStep":"docker compose up -d web"}]}`

func TestAnalyzeSuccessAndRequestShape(t *testing.T) {
	var gotKey, gotQuery, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotQuery = r.Header.Get("x-goog-api-key"), r.URL.RawQuery
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_, _ = w.Write([]byte(geminiBody("```json\n" + goodJSON + "\n```")))
	}))
	defer srv.Close()

	c := New("k123", "m", srv.URL)
	a, err := c.Analyze(context.Background(), sample)
	if err != nil {
		t.Fatal(err)
	}
	if !a.AI || a.FixCommand != "docker compose up -d web" || a.Severity != "critical" || len(a.DriftBreakdown) != 1 {
		t.Fatalf("%+v", a)
	}
	if gotKey != "k123" || strings.Contains(gotQuery, "k123") {
		t.Error("API key must travel in a header, never the URL")
	}
	if !strings.Contains(gotBody, "responseSchema") || !strings.Contains(gotBody, "application/json") {
		t.Error("must request schema-constrained JSON")
	}
}

func TestRetriesTransientThenSucceeds(t *testing.T) {
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) == 1 {
			http.Error(w, "overloaded", 503)
			return
		}
		_, _ = w.Write([]byte(geminiBody(goodJSON)))
	}))
	defer srv.Close()
	c := New("k", "m", srv.URL)
	c.retryDelay = time.Millisecond
	if _, err := c.Analyze(context.Background(), sample); err != nil || n != 2 {
		t.Fatalf("err=%v calls=%d", err, n)
	}
}

func TestDoesNotRetryClientErrors(t *testing.T) {
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		http.Error(w, "bad key", 403)
	}))
	defer srv.Close()
	c := New("k", "m", srv.URL)
	c.retryDelay = time.Millisecond
	if _, err := c.Analyze(context.Background(), sample); err == nil || n != 1 {
		t.Fatalf("err=%v calls=%d (4xx must not be retried)", err, n)
	}
}

func TestRejectsIncompleteAndNormalizesSeverity(t *testing.T) {
	if _, err := parseResponse([]byte(geminiBody(`{"severity":"info","summary":"x","fixCommand":""}`)), sample); err == nil {
		t.Fatal("missing fixCommand must be rejected")
	}
	if _, err := parseResponse([]byte(`{"candidates":[]}`), sample); err == nil {
		t.Fatal("no candidates must error")
	}
	a, err := parseResponse([]byte(geminiBody(`{"severity":"SEVERE","summary":"s","fixCommand":"a\nrm -rf /","explanation":"e"}`)), sample)
	if err != nil {
		t.Fatal(err)
	}
	if a.Severity != model.SevCritical {
		t.Errorf("unknown severity falls back to the max drift severity, got %q", a.Severity)
	}
	if a.FixCommand != "a" {
		t.Errorf("fix command must be a single line, got %q", a.FixCommand)
	}
}

func TestDisabledClient(t *testing.T) {
	if New("", "", "").Enabled() {
		t.Fatal("no key => disabled")
	}
	if _, err := New("", "", "").Analyze(context.Background(), sample); err == nil {
		t.Fatal("must error when disabled")
	}
}
