// Package model holds the domain types shared by the server and the agent.
//
// JSON field names are part of the wire contract: the agent pushes
// LiveSnapshot to POST /api/agent/state, and the persisted rows are returned to
// the dashboard as-is, so their names are snake_case.
package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"time"
)

// Drift types.
const (
	TypeEnvMismatch = "env_mismatch"
	TypeImageStale  = "image_stale"
	TypePortChanged = "port_changed"
	TypeMissing     = "missing_container"
	TypeExtra       = "extra_container"
)

// Severities.
const (
	SevCritical = "critical"
	SevWarning  = "warning"
	SevInfo     = "info"
)

// SeverityRank orders severities: critical > warning > info.
func SeverityRank(s string) int {
	switch s {
	case SevCritical:
		return 3
	case SevWarning:
		return 2
	case SevInfo:
		return 1
	}
	return 0
}

// ContainerState describes one service/container. The same shape is used for
// the live side (read from Docker by the agent) and the declared side (parsed
// from docker-compose.yml).
type ContainerState struct {
	// Name is the compose SERVICE name (live containers carry it in the
	// com.docker.compose.service label); for non-compose containers it is the
	// container name.
	Name  string            `json:"name"`
	Image string            `json:"image"`
	Env   map[string]string `json:"env"`
	// Ports are canonical "hostPort:containerPort/proto" strings.
	Ports   []string `json:"ports"`
	Running bool     `json:"running"`

	// Live-only (all optional so older agents keep working).
	Status        string `json:"status,omitempty"` // docker state: running, exited, ...
	ExitCode      *int   `json:"exit_code,omitempty"`
	ContainerName string `json:"container_name,omitempty"`

	// Declared-only.
	Restart string `json:"restart,omitempty"`
	// Unresolved lists parts of the declared service whose value depends on
	// variables DriftWatch cannot see ("image", "env:KEY"). They are skipped
	// when diffing instead of producing false positives.
	Unresolved []string `json:"unresolved,omitempty"`
}

// LiveSnapshot is what an agent pushes.
type LiveSnapshot struct {
	Containers   []ContainerState `json:"containers"`
	CapturedAt   string           `json:"captured_at"`
	Host         string           `json:"host,omitempty"`
	AgentVersion string           `json:"agent_version,omitempty"`
}

// Drift is one detected divergence between live and declared state.
type Drift struct {
	Type      string `json:"type"`
	Container string `json:"container"`
	// Subject disambiguates several drifts of the same type on one container
	// (the env var name for env_mismatch); empty otherwise.
	Subject  string `json:"subject,omitempty"`
	Live     string `json:"live"`
	Declared string `json:"declared"`
	Severity string `json:"severity"`
}

// Key identifies a drift across scans.
func (d Drift) Key() string { return d.Container + "\x00" + d.Type + "\x00" + d.Subject }

// Fingerprint is a stable SHA-256 over a drift set. It gates LLM calls: the
// same set of drifts never needs a second analysis.
func Fingerprint(ds []Drift) string {
	cp := append([]Drift(nil), ds...)
	sort.Slice(cp, func(i, j int) bool { return cp[i].Key() < cp[j].Key() })
	b, _ := json.Marshal(cp)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// StateHash is SHA-256 over the canonical live+declared state. It deliberately
// excludes captured_at / host / agent_version: those change on every push, and
// including them would make every scan look like a state change.
func StateHash(live, declared []ContainerState) string {
	b, _ := json.Marshal(struct {
		L []ContainerState `json:"l"`
		D []ContainerState `json:"d"`
	}{canonical(live), canonical(declared)})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// canonical returns a deep-enough copy with deterministic ordering. (Go's
// encoding/json already sorts map keys.)
func canonical(in []ContainerState) []ContainerState {
	out := make([]ContainerState, len(in))
	for i, c := range in {
		c.Ports = sortedCopy(c.Ports)
		c.Unresolved = sortedCopy(c.Unresolved)
		if c.Env == nil {
			c.Env = map[string]string{}
		}
		out[i] = c
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ContainerName < out[j].ContainerName
	})
	return out
}

func sortedCopy(s []string) []string {
	if len(s) == 0 {
		return []string{}
	}
	cp := append([]string(nil), s...)
	sort.Strings(cp)
	return cp
}

// ---- persisted rows ----------------------------------------------------

// Project is a monitored compose project. Secrets are never serialized.
type Project struct {
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	RepoOwner         string     `json:"repo_owner"`
	RepoName          string     `json:"repo_name"`
	RepoBranch        string     `json:"repo_branch"`
	ComposePath       string     `json:"compose_path"`
	GithubTokenEnc    *string    `json:"-"`
	AgentKeyHash      string     `json:"-"`
	DiscordWebhookURL string     `json:"-"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	UserID            *string    `json:"user_id"`
	LastScannedAt     *time.Time `json:"last_scanned_at"`
	LastAgentSeenAt   *time.Time `json:"last_agent_seen_at"`
	// EmailAlerts: send drift/offline alerts to the owner's account email.
	EmailAlerts bool `json:"email_alerts"`
}

// User is an account (GitHub OAuth, or legacy email/password).
type User struct {
	ID           string
	Email        string
	PasswordHash string
}

// Profile is the public slice of a user.
type Profile struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	GithubLogin string `json:"github_login"`
	AvatarURL   string `json:"avatar_url"`
}

// Snapshot is a persisted scan input. Sensitive env values are redacted.
type Snapshot struct {
	ID            string          `json:"id"`
	ProjectID     string          `json:"project_id"`
	StateHash     string          `json:"state_hash"`
	LiveState     json.RawMessage `json:"live_state"`
	DeclaredState json.RawMessage `json:"declared_state"`
	TakenAt       time.Time       `json:"taken_at"`
}

// DriftEvent is a persisted drift. An event is "open" while ResolvedAt is nil.
type DriftEvent struct {
	ID            string     `json:"id"`
	ProjectID     string     `json:"project_id"`
	SnapshotID    string     `json:"snapshot_id"`
	DriftType     string     `json:"drift_type"`
	ContainerName string     `json:"container_name"`
	Subject       string     `json:"subject"`
	LiveValue     *string    `json:"live_value"`
	DeclaredValue *string    `json:"declared_value"`
	Severity      string     `json:"severity"`
	AISummary     *string    `json:"ai_summary"`
	FixCommand    *string    `json:"fix_command"`
	AlertedAt     *time.Time `json:"alerted_at"`
	ResolvedAt    *time.Time `json:"resolved_at"`
	// Resolution: "auto" (drift disappeared), "manual" (user acknowledged while
	// still present), "manual_cleared" (acknowledged drift later went away).
	Resolution *string   `json:"resolution"`
	CreatedAt  time.Time `json:"created_at"`
}

// AsDrift converts a stored event back into a Drift.
func (e DriftEvent) AsDrift() Drift {
	d := Drift{Type: e.DriftType, Container: e.ContainerName, Subject: e.Subject, Severity: e.Severity}
	if e.LiveValue != nil {
		d.Live = *e.LiveValue
	}
	if e.DeclaredValue != nil {
		d.Declared = *e.DeclaredValue
	}
	return d
}
