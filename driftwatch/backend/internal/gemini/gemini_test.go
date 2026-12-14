package gemini

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

var sample = []model.Drift{{Type: model.TypeMissing, Container: "web", Declared: "nginx", Severity: model.SevCritical}}

const goodJSON = `{"severity":"critical","summary":"web is down","fixCommand":"docker compose up -d web","explanation":"crashed","driftBreakdown":[{"containerName":"web","driftType":"missing_container","fixStep":"docker compose up -d web"}]}`

// interactionBody is the documented Interactions API response shape.
func interactionBody(text string) string {
	b, _ := json.Marshal(map[string]any{
		"id": "int_1", "status": "completed",
		"steps": []any{
			map[string]any{"type": "user_input", "status": "done", "content": []any{map[string]any{"type": "text", "text": "prompt"}}},
			map[string]any{"type": "thought", "status": "done"},
			map[string]any{"type": "model_output", "status": "done", "content": []any{map[string]any{"type": "text", "text": text}}},
		},
	})
	return string(b)
}

func candidatesBody(text string) string {
	b, _ := json.Marshal(map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{map[string]any{"text": text}}}}}})
	return string(b)
}

func newClient(url string, o Options) *Client {
	o.APIKey, o.EndpointOverride = "k123", url
	c := New(o)
	c.retryDelay = time.Millisecond
	return c
}

func TestInteractionsRequestShapeAndParse(t *testing.T) {
	var gotKey, gotRev, gotQuery string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotRev, gotQuery = r.Header.Get("x-goog-api-key"), r.Header.Get("Api-Revision"), r.URL.RawQuery
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		_, _ = w.Write([]byte(interactionBody("```json\n" + goodJSON + "\n```")))
	}))
	defer srv.Close()

	a, err := newClient(srv.URL, Options{Model: "gemini-4-hydrogen"}).Analyze(context.Background(), sample)
	if err != nil {
		t.Fatal(err)
	}
	if !a.AI || a.FixCommand != "docker compose up -d web" || a.Severity != "critical" || len(a.DriftBreakdown) != 1 {
		t.Fatalf("%+v", a)
	}
	if gotKey != "k123" || strings.Contains(gotQuery, "k123") {
		t.Error("API key must travel in a header, never the URL")
	}
	if gotRev == "" {
		t.Error("Api-Revision header must be sent")
	}
	if body["model"] != "gemini-4-hydrogen" || body["store"] != false {
		t.Errorf("model/store: %v", body)
	}
	rf, _ := body["response_format"].(map[string]any)
	if rf["type"] != "text" || rf["mime_type"] != "application/json" || rf["schema"] == nil {
		t.Errorf("response_format: %v", rf)
	}
	if _, hasContents := body["contents"]; hasContents {
		t.Error("interactions mode must not send generateContent fields")
	}
	if s, _ := json.Marshal(rf["schema"]); strings.Contains(string(s), `"OBJECT"`) {
		t.Error("interactions schema must use standard lowercase JSON Schema types")
	}
}

func TestGenerateContentModeStillWorks(t *testing.T) {
	var body map[string]any
	var gotRev string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRev = r.Header.Get("Api-Revision")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		_, _ = w.Write([]byte(candidatesBody(goodJSON)))
	}))
	defer srv.Close()

	a, err := newClient(srv.URL, Options{API: APIGenerateContent}).Analyze(context.Background(), sample)
	if err != nil || !a.AI {
		t.Fatalf("%v %+v", err, a)
	}
	gc, _ := body["generationConfig"].(map[string]any)
	schema, _ := json.Marshal(gc["responseSchema"])
	if gc["responseMimeType"] != "application/json" || !strings.Contains(string(schema), `"OBJECT"`) || strings.Contains(string(schema), `"object"`) {
		t.Errorf("generateContent needs upper-case OpenAPI types: %s", schema)
	}
	if gotRev != "" {
		t.Error("Api-Revision belongs to the Interactions API only")
	}
}

func TestRetriesTransientThenSucceeds(t *testing.T) {
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) == 1 {
			http.Error(w, "overloaded", 503)
			return
		}
		_, _ = w.Write([]byte(interactionBody(goodJSON)))
	}))
	defer srv.Close()
	if _, err := newClient(srv.URL, Options{}).Analyze(context.Background(), sample); err != nil || n != 2 {
		t.Fatalf("err=%v calls=%d", err, n)
	}
}

func TestFallbackModelUsedWhenPrimaryFails(t *testing.T) {
	var mu sync.Mutex
	var order []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &b)
		m, _ := b["model"].(string)
		mu.Lock()
		order = append(order, m)
		mu.Unlock()
		if m == "primary" {
			http.Error(w, "model not found", 404)
			return
		}
		_, _ = w.Write([]byte(interactionBody(goodJSON)))
	}))
	defer srv.Close()

	a, err := newClient(srv.URL, Options{Model: "primary", FallbackModel: "fallback"}).Analyze(context.Background(), sample)
	if err != nil || a == nil {
		t.Fatalf("err=%v", err)
	}
	if strings.Join(order, ",") != "primary,fallback" {
		t.Fatalf("a 404 must not be retried, then the fallback is used once: %v", order)
	}
}

func TestAllModelsFailReturnsError(t *testing.T) {
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		http.Error(w, "bad key", 403)
	}))
	defer srv.Close()
	if _, err := newClient(srv.URL, Options{Model: "a", FallbackModel: "b"}).Analyze(context.Background(), sample); err == nil || n != 2 {
		t.Fatalf("err=%v calls=%d (one try per model, no retries on 4xx)", err, n)
	}
}

func TestNoFallbackWhenSameOrEmpty(t *testing.T) {
	if got := len(New(Options{Model: "x", FallbackModel: "x"}).models); got != 1 {
		t.Errorf("same fallback must be dropped, got %d", got)
	}
	if got := len(New(Options{Model: "x", FallbackModel: ""}).models); got != 1 {
		t.Errorf("empty fallback disables it, got %d", got)
	}
	if c := New(Options{}); c.models[0] != DefaultModel || c.api != APIInteractions {
		t.Errorf("defaults: %+v", c)
	}
}

func TestExtractInteractionText(t *testing.T) {
	// the LAST model_output step wins; non-text content is skipped; thoughts are ignored
	raw := `{"status":"completed","steps":[
		{"type":"model_output","content":[{"type":"text","text":"old"}]},
		{"type":"thought"},
		{"type":"model_output","content":[{"type":"image","text":"x"},{"type":"text","text":"he"},{"type":"text","text":"llo"}]}]}`
	if got, err := extractInteractionText([]byte(raw)); err != nil || got != "hello" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := extractInteractionText([]byte(`{"status":"failed","steps":[]}`)); err == nil {
		t.Error("failed interaction must error")
	}
	if _, err := extractInteractionText([]byte(`{"status":"completed","steps":[{"type":"user_input"}]}`)); err == nil {
		t.Error("no model_output must error")
	}
	if got, _ := extractInteractionText([]byte(`{"output_text":"sugar"}`)); got != "sugar" {
		t.Errorf("output_text convenience field: %q", got)
	}
}

func TestRejectsIncompleteAndNormalizes(t *testing.T) {
	if _, err := parseAnalysis(`{"severity":"info","summary":"x","fixCommand":""}`, sample); err == nil {
		t.Fatal("missing fixCommand must be rejected")
	}
	if _, err := parseAnalysis(`not json`, sample); err == nil {
		t.Fatal("garbage must be rejected")
	}
	a, err := parseAnalysis(`{"severity":"SEVERE","summary":"s","fixCommand":"a\nrm -rf /","explanation":"e"}`, sample)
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

func TestToOpenAPI(t *testing.T) {
	out, _ := json.Marshal(toOpenAPI(jsonSchema))
	s := string(out)
	for _, want := range []string{`"type":"OBJECT"`, `"type":"ARRAY"`, `"type":"STRING"`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
	if strings.Contains(s, `"type":"object"`) {
		t.Error("lowercase type leaked")
	}
	if strings.Contains(s, `"OBJECT"`) == false || strings.Contains(s, "properties") == false {
		t.Error("structure lost")
	}
	// the source schema must not be mutated
	if jsonSchema["type"] != "object" {
		t.Error("toOpenAPI mutated the original")
	}
}

func TestDisabledClient(t *testing.T) {
	if New(Options{}).Enabled() {
		t.Fatal("no key => disabled")
	}
	if _, err := New(Options{}).Analyze(context.Background(), sample); err == nil {
		t.Fatal("must error when disabled")
	}
}
