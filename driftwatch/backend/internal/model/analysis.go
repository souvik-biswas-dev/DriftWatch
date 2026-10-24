package model

// Analysis is a human-readable assessment of a set of drifts. It is produced
// either by the LLM (AI=true) or by deterministic rules (AI=false).
type Analysis struct {
	Severity       string      `json:"severity"`
	Summary        string      `json:"summary"`
	FixCommand     string      `json:"fixCommand"`
	Explanation    string      `json:"explanation"`
	DriftBreakdown []Breakdown `json:"driftBreakdown"`
	AI             bool        `json:"ai"`
}

// Breakdown is the remediation step for one drift.
type Breakdown struct {
	ContainerName string `json:"containerName"`
	DriftType     string `json:"driftType"`
	FixStep       string `json:"fixStep"`
}

// FixFor returns the remediation step recorded for a drift, or "".
func (a *Analysis) FixFor(d Drift) string {
	if a == nil {
		return ""
	}
	for _, b := range a.DriftBreakdown {
		if b.ContainerName == d.Container && b.DriftType == d.Type && b.FixStep != "" {
			return b.FixStep
		}
	}
	return a.FixCommand
}
