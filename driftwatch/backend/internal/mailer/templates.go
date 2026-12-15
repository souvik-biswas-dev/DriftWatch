package mailer

import (
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

const maxListed = 10

// AlertData feeds DriftAlert.
type AlertData struct {
	Project      string
	DashboardURL string // link to the project page, may be empty
	Analysis     *model.Analysis
	Fresh        []model.Drift // newly detected drifts in this scan
	TotalOpen    int
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func describe(d model.Drift) string {
	switch d.Type {
	case model.TypeMissing:
		return fmt.Sprintf("%s is missing (%s); declared %s", d.Container, d.Live, d.Declared)
	case model.TypeExtra:
		return fmt.Sprintf("%s is running but is not in docker-compose.yml (%s)", d.Container, d.Live)
	case model.TypeImageStale:
		return fmt.Sprintf("%s runs image %s; declared %s", d.Container, d.Live, d.Declared)
	case model.TypeEnvMismatch:
		return fmt.Sprintf("%s env differs: live %s, declared %s", d.Container, d.Live, d.Declared)
	case model.TypePortChanged:
		return fmt.Sprintf("%s ports differ: live %s, declared %s", d.Container, d.Live, d.Declared)
	}
	return d.Container + " " + d.Type
}

// DriftAlert renders the "new drift detected" email.
func DriftAlert(d AlertData) Message {
	a := d.Analysis
	if a == nil {
		a = &model.Analysis{Severity: model.SevWarning}
	}
	n := len(d.Fresh)
	subject := fmt.Sprintf("[DriftWatch] %s drift in %s (%d new)", a.Severity, clip(oneLine(d.Project), 60), n)

	var tb, hb strings.Builder
	fmt.Fprintf(&tb, "DriftWatch detected %d new drift(s) in %q (%d open in total).\n\nSeverity: %s\n", n, d.Project, d.TotalOpen, a.Severity)
	if a.Summary != "" {
		fmt.Fprintf(&tb, "\n%s\n", a.Summary)
	}
	tb.WriteString("\nWhat changed:\n")
	for i, dr := range d.Fresh {
		if i == maxListed {
			fmt.Fprintf(&tb, "  ...and %d more\n", n-maxListed)
			break
		}
		fmt.Fprintf(&tb, "  - [%s] %s\n", dr.Severity, describe(dr))
	}
	if a.FixCommand != "" {
		fmt.Fprintf(&tb, "\nSuggested fix:\n  %s\n", a.FixCommand)
	}
	if d.DashboardURL != "" {
		fmt.Fprintf(&tb, "\nOpen the project: %s\n", d.DashboardURL)
	}
	tb.WriteString("\nYou receive this because email alerts are enabled for this project. Turn them off in the project sidebar.\n")

	e := html.EscapeString
	hb.WriteString(`<div style="font-family:-apple-system,Segoe UI,Roboto,Arial,sans-serif;max-width:560px;margin:0 auto;color:#111">`)
	fmt.Fprintf(&hb, `<h2 style="margin:0 0 4px">Drift detected in %s</h2>`, e(d.Project))
	fmt.Fprintf(&hb, `<p style="margin:0 0 16px;color:#555">%d new, %d open &middot; severity <b style="color:%s">%s</b></p>`,
		n, d.TotalOpen, sevColor(a.Severity), e(a.Severity))
	if a.Summary != "" {
		fmt.Fprintf(&hb, `<p>%s</p>`, e(a.Summary))
	}
	hb.WriteString(`<table style="border-collapse:collapse;width:100%;font-size:13px">`)
	for i, dr := range d.Fresh {
		if i == maxListed {
			fmt.Fprintf(&hb, `<tr><td colspan="2" style="padding:6px 0;color:#777">…and %d more</td></tr>`, n-maxListed)
			break
		}
		fmt.Fprintf(&hb, `<tr><td style="padding:6px 8px 6px 0;vertical-align:top;white-space:nowrap"><b style="color:%s">%s</b></td><td style="padding:6px 0;border-bottom:1px solid #eee">%s</td></tr>`,
			sevColor(dr.Severity), e(dr.Severity), e(describe(dr)))
	}
	hb.WriteString(`</table>`)
	if a.FixCommand != "" {
		fmt.Fprintf(&hb, `<p style="margin:16px 0 4px;color:#555">Suggested fix</p><pre style="background:#0b0f0d;color:#5cf0a8;padding:12px;border-radius:6px;overflow-x:auto;font-size:12px">%s</pre>`, e(a.FixCommand))
	}
	if d.DashboardURL != "" {
		fmt.Fprintf(&hb, `<p><a href="%s" style="display:inline-block;background:#1fd27a;color:#0b0f0d;padding:10px 16px;border-radius:6px;text-decoration:none;font-weight:600">Open project</a></p>`, e(d.DashboardURL))
	}
	hb.WriteString(`<p style="color:#888;font-size:12px;margin-top:24px">You receive this because email alerts are enabled for this project. Turn them off in the project sidebar.</p></div>`)

	return Message{Subject: subject, HTML: hb.String(), Text: tb.String(), Tags: []string{"drift-alert"}}
}

// AgentOffline renders the "agent stopped reporting" email.
func AgentOffline(project, dashboardURL string, silentFor time.Duration) Message {
	mins := int(silentFor.Round(time.Minute) / time.Minute)
	subject := fmt.Sprintf("[DriftWatch] agent offline for %s", clip(oneLine(project), 60))
	text := fmt.Sprintf("The DriftWatch agent for %q has not reported for about %d minutes.\n\n"+
		"Drift detection for this project is paused until it reconnects. Check that the agent process or container is running on your server and can reach DriftWatch.\n", project, mins)
	if dashboardURL != "" {
		text += "\nOpen the project: " + dashboardURL + "\n"
	}
	e := html.EscapeString
	h := fmt.Sprintf(`<div style="font-family:-apple-system,Segoe UI,Roboto,Arial,sans-serif;max-width:560px;margin:0 auto;color:#111"><h2 style="margin:0 0 8px">Agent offline: %s</h2><p>The DriftWatch agent has not reported for about <b>%d minutes</b>. Drift detection for this project is paused until it reconnects.</p><p>Check that the agent process or container is running on your server and can reach DriftWatch.</p>`, e(project), mins)
	if dashboardURL != "" {
		h += fmt.Sprintf(`<p><a href="%s" style="display:inline-block;background:#1fd27a;color:#0b0f0d;padding:10px 16px;border-radius:6px;text-decoration:none;font-weight:600">Open project</a></p>`, e(dashboardURL))
	}
	h += `</div>`
	return Message{Subject: subject, HTML: h, Text: text, Tags: []string{"agent-offline"}}
}

// TestEmail renders the message behind the dashboard's "Send test email" button.
func TestEmail(project string) Message {
	return Message{
		Subject: "[DriftWatch] test email",
		Text:    fmt.Sprintf("This is a test email from DriftWatch for the project %q. Email alerts are working.\n", project),
		HTML: fmt.Sprintf(`<div style="font-family:-apple-system,Segoe UI,Roboto,Arial,sans-serif"><h2>Email alerts are working</h2><p>This is a test email from DriftWatch for the project <b>%s</b>.</p></div>`,
			html.EscapeString(project)),
		Tags: []string{"test"},
	}
}

func sevColor(sev string) string {
	switch sev {
	case model.SevCritical:
		return "#d92d20"
	case model.SevWarning:
		return "#b54708"
	}
	return "#175cd3"
}
