package discord

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

func TestValidateWebhookURL(t *testing.T) {
	good := []string{"https://discord.com/api/webhooks/1/abc", "https://discordapp.com/api/webhooks/1/abc", "https://canary.discord.com/api/webhooks/1/x"}
	bad := []string{"http://discord.com/api/webhooks/1/abc", "https://evil.com/api/webhooks/1/abc",
		"https://discord.com.evil.com/api/webhooks/1/a", "https://169.254.169.254/latest", "https://discord.com/other", "", "not a url"}
	for _, g := range good {
		if err := ValidateWebhookURL(g); err != nil {
			t.Errorf("%s should be valid: %v", g, err)
		}
	}
	for _, b := range bad {
		if ValidateWebhookURL(b) == nil {
			t.Errorf("%q must be rejected (SSRF)", b)
		}
	}
}

func TestSendAlertPayloadAndLimits(t *testing.T) {
	var payload struct {
		Embeds []struct {
			Title  string `json:"title"`
			Color  int    `json:"color"`
			Fields []struct{ Name, Value string }
		} `json:"embeds"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &payload)
		w.WriteHeader(204)
	}))
	defer srv.Close()

	long := strings.Repeat("x", 5000)
	a := &model.Analysis{Severity: model.SevCritical, Summary: long, FixCommand: long, Explanation: long}
	var fresh []model.Drift
	for i := 0; i < 20; i++ {
		fresh = append(fresh, model.Drift{Type: model.TypeMissing, Container: "svc", Live: "not running", Declared: "img"})
	}
	if err := New("").SendDriftAlert(context.Background(), srv.URL, "proj", a, fresh, 20); err != nil {
		t.Fatal(err)
	}
	e := payload.Embeds[0]
	if e.Color != 15158332 || !strings.Contains(e.Title, "proj") {
		t.Errorf("%+v", e)
	}
	for _, f := range e.Fields {
		if len([]rune(f.Value)) > 1024 {
			t.Errorf("field %q exceeds Discord's 1024 limit (%d)", f.Name, len([]rune(f.Value)))
		}
	}
}

func TestNoURLIsNoop(t *testing.T) {
	if err := New("").SendDriftAlert(context.Background(), "", "p", &model.Analysis{}, nil, 0); err != nil {
		t.Fatal(err)
	}
}

func TestErrorStatusSurfaces(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", 400) }))
	defer srv.Close()
	if err := New("").SendDriftAlert(context.Background(), srv.URL, "p", &model.Analysis{Severity: "info"}, nil, 0); err == nil {
		t.Fatal("non-2xx must error")
	}
}
