package scheduler

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/souvik-biswas-dev/driftwatch/internal/cache"
	"github.com/souvik-biswas-dev/driftwatch/internal/mailer"
	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

type fakeMail struct {
	mu      sync.Mutex
	enabled bool
	sent    []mailer.Message
}

func (f *fakeMail) Enabled() bool { return f.enabled }
func (f *fakeMail) Send(_ context.Context, m mailer.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, m)
	return nil
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func newSched(t *testing.T, fm *fakeMail, d Deps) *Scheduler {
	t.Helper()
	d.Cache, d.Mail = cache.NewMemory(), fm
	if d.DashboardURL == "" {
		d.DashboardURL = "https://app.example.com/"
	}
	s := New(d)
	s.ownerEmail = func(context.Context, *model.Project) string { return "owner@example.com" }
	return s
}

func proj(on bool) *model.Project { return &model.Project{ID: "p1", Name: "Shop", EmailAlerts: on} }

func drift(sev string) model.Drift {
	return model.Drift{Type: model.TypeMissing, Container: "web", Live: "not running", Declared: "nginx", Severity: sev}
}

func TestEmailDriftAlertGating(t *testing.T) {
	ctx := context.Background()
	an := &model.Analysis{Severity: model.SevCritical, Summary: "s", FixCommand: "docker compose up -d web"}

	fm := &fakeMail{enabled: true}
	s := newSched(t, fm, Deps{})

	if s.emailDriftAlert(ctx, proj(false), an, []model.Drift{drift(model.SevCritical)}, 1, quiet) || len(fm.sent) != 0 {
		t.Fatal("alerts off for the project: must not send")
	}
	if s.emailDriftAlert(ctx, proj(true), an, []model.Drift{drift(model.SevInfo)}, 1, quiet) || len(fm.sent) != 0 {
		t.Fatal("info-only drifts are below the default warning threshold")
	}
	if !s.emailDriftAlert(ctx, proj(true), an, []model.Drift{drift(model.SevInfo), drift(model.SevCritical)}, 2, quiet) || len(fm.sent) != 1 {
		t.Fatal("critical drift must send exactly one email")
	}
	m := fm.sent[0]
	if m.To != "owner@example.com" || !strings.Contains(m.Subject, "Shop") || !strings.Contains(m.Subject, "(1 new)") {
		t.Errorf("only the drift above the threshold is counted: %+v", m)
	}
	if !strings.Contains(m.HTML, "https://app.example.com/dashboard/p1") {
		t.Error("link must point at the project page without a double slash")
	}

	// owner without an email address
	s.ownerEmail = func(context.Context, *model.Project) string { return "" }
	if s.emailDriftAlert(ctx, proj(true), an, []model.Drift{drift(model.SevCritical)}, 1, quiet) || len(fm.sent) != 1 {
		t.Fatal("no recipient: must not send")
	}
	// mail not configured on the server
	off := newSched(t, &fakeMail{enabled: false}, Deps{})
	if off.emailDriftAlert(ctx, proj(true), an, []model.Drift{drift(model.SevCritical)}, 1, quiet) {
		t.Fatal("server without Brevo configured must not send")
	}
	// lowering the threshold lets info drifts through
	low := newSched(t, &fakeMail{enabled: true}, Deps{EmailMinSeverity: model.SevInfo})
	if !low.emailDriftAlert(ctx, proj(true), an, []model.Drift{drift(model.SevInfo)}, 1, quiet) {
		t.Fatal("EMAIL_MIN_SEVERITY=info must allow info drifts")
	}
}

func TestEmailBudgets(t *testing.T) {
	ctx := context.Background()
	s := newSched(t, &fakeMail{enabled: true}, Deps{EmailProjectHourlyLimit: 2, EmailDailyLimit: 3})

	if !s.allowEmail(ctx, "a", quiet) || !s.allowEmail(ctx, "a", quiet) {
		t.Fatal("first two emails for a project are allowed")
	}
	if s.allowEmail(ctx, "a", quiet) {
		t.Fatal("third email within the hour must be blocked (per-project cap)")
	}
	if !s.allowEmail(ctx, "b", quiet) {
		t.Fatal("another project has its own hourly budget")
	}
	// 3 emails sent today in total (a, a, b): the daily cap now applies to everyone
	if s.allowEmail(ctx, "c", quiet) {
		t.Fatal("global daily cap must block further emails")
	}
}

func TestShouldAlertOffline(t *testing.T) {
	stale := 3 * time.Minute
	cases := []struct {
		sinceBoot time.Duration
		already   bool
		want      bool
	}{
		{10 * time.Minute, false, true},
		{1 * time.Minute, false, false}, // grace period after boot: agents may still be reconnecting
		{10 * time.Minute, true, false}, // one alert per outage
	}
	for _, c := range cases {
		if got := shouldAlertOffline(c.sinceBoot, stale, c.already); got != c.want {
			t.Errorf("shouldAlertOffline(%v,%v) = %v, want %v", c.sinceBoot, c.already, got, c.want)
		}
	}
}

func TestOfflineAlertOncePerOutageAndRearms(t *testing.T) {
	ctx := context.Background()
	fm := &fakeMail{enabled: true}
	s := newSched(t, fm, Deps{AgentStaleAfter: 3 * time.Minute})
	p := proj(true)

	s.maybeAlertOffline(ctx, p, 5*time.Minute, quiet)
	if len(fm.sent) != 0 {
		t.Fatal("inside the post-boot grace period nothing may be sent")
	}
	s.bootAt = time.Now().Add(-10 * time.Minute)
	s.maybeAlertOffline(ctx, p, 5*time.Minute, quiet)
	s.maybeAlertOffline(ctx, p, 6*time.Minute, quiet)
	if len(fm.sent) != 1 || !strings.Contains(fm.sent[0].Subject, "agent offline") {
		t.Fatalf("exactly one offline email per outage, got %d", len(fm.sent))
	}
	s.clearOffline(ctx, p.ID) // the agent came back
	s.maybeAlertOffline(ctx, p, 5*time.Minute, quiet)
	if len(fm.sent) != 2 {
		t.Fatal("a new outage must alert again")
	}
	s.maybeAlertOffline(ctx, proj(false), 5*time.Minute, quiet)
	if len(fm.sent) != 2 {
		t.Fatal("alerts off: no offline email")
	}
}
