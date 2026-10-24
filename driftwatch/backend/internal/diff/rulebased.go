package diff

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

var safeShell = regexp.MustCompile(`^[A-Za-z0-9_.@%+=:,/-]+$`)

func shellQuote(s string) string {
	if safeShell.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// FixCommand suggests a command that reconciles one drift. These are
// suggestions shown to the user; DriftWatch never executes them.
func FixCommand(d model.Drift) string {
	svc := shellQuote(d.Container)
	switch d.Type {
	case model.TypeMissing:
		return "docker compose up -d " + svc
	case model.TypeImageStale:
		return fmt.Sprintf("docker compose pull %s && docker compose up -d %s", svc, svc)
	case model.TypeEnvMismatch, model.TypePortChanged:
		return "docker compose up -d --force-recreate " + svc
	case model.TypeExtra:
		return "docker stop " + svc
	}
	return "docker compose up -d"
}

// RuleBased builds an Analysis without an LLM, so detection, dashboard fix
// commands and alerts all work with AI switched off.
func RuleBased(ds []model.Drift) *model.Analysis {
	a := &model.Analysis{Severity: model.SevInfo}
	if len(ds) == 0 {
		return a
	}
	counts := map[string]int{}
	containers := map[string]bool{}
	top := ds[0]
	for _, d := range ds {
		counts[d.Type]++
		containers[d.Container] = true
		if model.SeverityRank(d.Severity) > model.SeverityRank(top.Severity) {
			top = d
		}
		a.DriftBreakdown = append(a.DriftBreakdown, model.Breakdown{
			ContainerName: d.Container, DriftType: d.Type, FixStep: FixCommand(d),
		})
	}
	a.Severity = top.Severity
	a.FixCommand = FixCommand(top)

	var parts []string
	for _, t := range []string{model.TypeMissing, model.TypeExtra, model.TypeImageStale, model.TypeEnvMismatch, model.TypePortChanged} {
		if n := counts[t]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, strings.ReplaceAll(t, "_", " ")))
		}
	}
	a.Summary = fmt.Sprintf("%d drift(s) across %d container(s): %s.", len(ds), len(containers), strings.Join(parts, ", "))
	a.Explanation = "Live Docker state no longer matches docker-compose.yml in git. " +
		"Re-run `docker compose up -d` from the declared compose file to reconcile, " +
		"or update the file if the live change was intentional."
	return a
}
