package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/souvik-biswas-dev/driftwatch/internal/discord"
	"github.com/souvik-biswas-dev/driftwatch/internal/mailer"
	"github.com/souvik-biswas-dev/driftwatch/internal/model"
	"github.com/souvik-biswas-dev/driftwatch/internal/store"
)

var (
	repoPart = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
	branchRe = regexp.MustCompile(`^[A-Za-z0-9_./-]{1,200}$`)
	pathRe   = regexp.MustCompile(`^[A-Za-z0-9_./-]{1,200}$`)
	uuidRe   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// AgentKeyHeader carries the plaintext agent key; only its hash is stored.
const AgentKeyHeader = "X-DriftWatch-Agent-Key"

// HashAgentKey is the lowercase hex SHA-256 of an agent key.
func HashAgentKey(k string) string {
	sum := sha256.Sum256([]byte(k))
	return hex.EncodeToString(sum[:])
}

func newAgentKey() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "dw_" + hex.EncodeToString(b)
}

// projectResponse is the public shape of a project: secrets are never exposed,
// only whether they are set.
type projectResponse struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	RepoOwner       string     `json:"repo_owner"`
	RepoName        string     `json:"repo_name"`
	RepoBranch      string     `json:"repo_branch"`
	ComposePath     string     `json:"compose_path"`
	HasGithubToken  bool       `json:"has_github_token"`
	HasDiscordHook  bool       `json:"has_discord_webhook"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	UserID          *string    `json:"user_id"`
	LastScannedAt   *time.Time `json:"last_scanned_at"`
	LastAgentSeenAt *time.Time `json:"last_agent_seen_at"`
	AgentConnected  bool       `json:"agent_connected"`
	EmailAlerts     bool       `json:"email_alerts"`
}

func (s *Server) toResponse(p *model.Project) projectResponse {
	connected := p.LastAgentSeenAt != nil && time.Since(*p.LastAgentSeenAt) < s.Cfg.AgentStaleAfter
	return projectResponse{
		ID: p.ID, Name: p.Name, RepoOwner: p.RepoOwner, RepoName: p.RepoName, RepoBranch: p.RepoBranch,
		ComposePath:    p.ComposePath,
		HasGithubToken: p.GithubTokenEnc != nil && *p.GithubTokenEnc != "",
		HasDiscordHook: p.DiscordWebhookURL != "",
		CreatedAt:      p.CreatedAt, UpdatedAt: p.UpdatedAt, UserID: p.UserID,
		LastScannedAt: p.LastScannedAt, LastAgentSeenAt: p.LastAgentSeenAt, AgentConnected: connected,
		EmailAlerts: p.EmailAlerts,
	}
}

type createProjectIn struct {
	Name              string `json:"name"`
	RepoOwner         string `json:"repo_owner"`
	RepoName          string `json:"repo_name"`
	RepoBranch        string `json:"repo_branch"`
	ComposePath       string `json:"compose_path"`
	GithubToken       string `json:"github_token"`
	DiscordWebhookURL string `json:"discord_webhook_url"`
	// EmailAlerts: nil means "on when the server can send email".
	EmailAlerts *bool `json:"email_alerts"`
}

func (s *Server) createProject(c *gin.Context) {
	var in createProjectIn
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, 400, "invalid JSON body", "VALIDATION_ERROR")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.RepoOwner, in.RepoName = strings.TrimSpace(in.RepoOwner), strings.TrimSpace(in.RepoName)
	in.RepoBranch = strings.TrimSpace(in.RepoBranch)
	in.ComposePath = strings.TrimPrefix(strings.TrimSpace(in.ComposePath), "/")
	in.DiscordWebhookURL = strings.TrimSpace(in.DiscordWebhookURL)
	if in.RepoBranch == "" {
		in.RepoBranch = "main"
	}

	switch {
	case in.Name == "" || len(in.Name) > 100:
		fail(c, 400, "name: required, max 100 characters", "VALIDATION_ERROR")
		return
	case !repoPart.MatchString(in.RepoOwner):
		fail(c, 400, "repo_owner: invalid", "VALIDATION_ERROR")
		return
	case !repoPart.MatchString(in.RepoName):
		fail(c, 400, "repo_name: invalid", "VALIDATION_ERROR")
		return
	case !branchRe.MatchString(in.RepoBranch) || strings.Contains(in.RepoBranch, ".."):
		fail(c, 400, "repo_branch: invalid", "VALIDATION_ERROR")
		return
	case in.ComposePath != "" && (!pathRe.MatchString(in.ComposePath) || strings.Contains(in.ComposePath, "..")):
		fail(c, 400, "compose_path: invalid", "VALIDATION_ERROR")
		return
	}
	if in.DiscordWebhookURL != "" {
		if err := discord.ValidateWebhookURL(in.DiscordWebhookURL); err != nil {
			fail(c, 400, "discord_webhook_url: "+err.Error(), "VALIDATION_ERROR")
			return
		}
	}

	var tokenEnc *string
	if in.GithubToken != "" {
		enc, err := s.Box.Encrypt(in.GithubToken)
		if err != nil {
			fail(c, 500, "could not secure github token", "ENCRYPT_ERROR")
			return
		}
		tokenEnc = &enc
	}

	// The agent key is shown once; only its SHA-256 hash is stored.
	key := newAgentKey()
	p, err := s.Store.CreateProject(c.Request.Context(), store.NewProject{
		Name: in.Name, RepoOwner: in.RepoOwner, RepoName: in.RepoName, RepoBranch: in.RepoBranch,
		ComposePath: in.ComposePath, GithubTokenEnc: tokenEnc, DiscordWebhookURL: in.DiscordWebhookURL,
		AgentKeyHash: HashAgentKey(key), UserID: userID(c),
		EmailAlerts: s.emailEnabled() && (in.EmailAlerts == nil || *in.EmailAlerts),
	})
	if err != nil || p == nil {
		slog.Error("create project", "error", err)
		fail(c, 500, "could not create project", "CREATE_ERROR")
		return
	}
	s.Sched.Register(p.ID)

	// Standard envelope; `agent_key` is a sibling field the dashboard reads.
	c.JSON(201, gin.H{
		"data":      s.toResponse(p),
		"agent_key": key,
		"message":   "project created — save the agent_key now, it is shown only once",
	})
}

func (s *Server) listProjects(c *gin.Context) {
	ps, err := s.Store.ListProjectsForUser(c.Request.Context(), userID(c))
	if err != nil {
		fail(c, 500, "could not list projects", "LIST_ERROR")
		return
	}
	out := make([]projectResponse, len(ps))
	for i := range ps {
		out[i] = s.toResponse(&ps[i])
	}
	ok(c, 200, out, "")
}

// ownedProject loads :id and enforces ownership; writes the error response and
// returns nil when the project is missing or belongs to someone else.
func (s *Server) ownedProject(c *gin.Context) *model.Project {
	id := c.Param("id")
	if !uuidRe.MatchString(id) {
		fail(c, 400, "invalid project id", "INVALID_ID")
		return nil
	}
	p, err := s.Store.ProjectForUser(c.Request.Context(), id, userID(c))
	if err != nil {
		fail(c, 500, "could not load project", "INTERNAL")
		return nil
	}
	if p == nil {
		fail(c, 404, "project not found", "NOT_FOUND")
		return nil
	}
	return p
}

func (s *Server) getProject(c *gin.Context) {
	p := s.ownedProject(c)
	if p == nil {
		return
	}
	snap, err := s.Store.LatestSnapshot(c.Request.Context(), p.ID)
	if err != nil {
		slog.Warn("latest snapshot", "project_id", p.ID, "error", err)
		snap = nil
	}
	ok(c, 200, gin.H{"project": s.toResponse(p), "latest_snapshot": snap}, "")
}

func (s *Server) deleteProject(c *gin.Context) {
	id := c.Param("id")
	if !uuidRe.MatchString(id) {
		fail(c, 400, "invalid project id", "INVALID_ID")
		return
	}
	n, err := s.Store.DeleteProjectForUser(c.Request.Context(), id, userID(c))
	if err != nil {
		fail(c, 500, "could not delete project", "DELETE_ERROR")
		return
	}
	if n == 0 {
		fail(c, 404, "project not found", "NOT_FOUND")
		return
	}
	s.Sched.Unregister(id)
	ok(c, 200, nil, "project deleted")
}

// rotateAgentKey issues a new agent key and invalidates the old one — the
// recovery path when a key is lost or leaked.
func (s *Server) rotateAgentKey(c *gin.Context) {
	p := s.ownedProject(c)
	if p == nil {
		return
	}
	key := newAgentKey()
	if _, err := s.Store.SetAgentKeyHash(c.Request.Context(), p.ID, userID(c), HashAgentKey(key)); err != nil {
		fail(c, 500, "could not rotate agent key", "KEY_STORE_ERROR")
		return
	}
	ok(c, 200, gin.H{"agent_key": key}, "agent key rotated — update your agent; the old key no longer works")
}

// scanNow forces an immediate re-scan against the last pushed agent state.
func (s *Server) scanNow(c *gin.Context) {
	p := s.ownedProject(c)
	if p == nil {
		return
	}
	s.Sched.Register(p.ID)
	s.Sched.Trigger(p.ID, true)
	ok(c, 202, nil, "scan queued")
}

func (s *Server) emailEnabled() bool { return s.Mail != nil && s.Mail.Enabled() }

type updateProjectIn struct {
	EmailAlerts *bool `json:"email_alerts"`
}

// updateProject changes the settings that can be edited after creation.
// Currently: email_alerts.
func (s *Server) updateProject(c *gin.Context) {
	p := s.ownedProject(c)
	if p == nil {
		return
	}
	var in updateProjectIn
	if err := c.ShouldBindJSON(&in); err != nil || in.EmailAlerts == nil {
		fail(c, 400, "email_alerts (boolean) is required", "VALIDATION_ERROR")
		return
	}
	if *in.EmailAlerts && !s.emailEnabled() {
		fail(c, 503, "email alerts are not configured on this server", "EMAIL_DISABLED")
		return
	}
	if _, err := s.Store.SetEmailAlerts(c.Request.Context(), p.ID, userID(c), *in.EmailAlerts); err != nil {
		fail(c, 500, "could not update project", "UPDATE_ERROR")
		return
	}
	p.EmailAlerts = *in.EmailAlerts
	ok(c, 200, s.toResponse(p), "project updated")
}

// testEmail sends a test message to the owner's account email so they can
// confirm delivery before relying on alerts.
func (s *Server) testEmail(c *gin.Context) {
	p := s.ownedProject(c)
	if p == nil {
		return
	}
	if !s.emailEnabled() {
		fail(c, 503, "email alerts are not configured on this server", "EMAIL_DISABLED")
		return
	}
	if !s.testLimit.allow(userID(c)) {
		fail(c, 429, "too many test emails; try again in a few minutes", "RATE_LIMITED")
		return
	}
	prof, err := s.Store.UserProfile(c.Request.Context(), userID(c))
	if err != nil || prof == nil {
		fail(c, 500, "could not load your account", "INTERNAL")
		return
	}
	if prof.Email == "" {
		fail(c, 400, "your account has no email address; make a verified email available to GitHub and sign in again", "NO_EMAIL")
		return
	}
	msg := mailer.TestEmail(p.Name)
	msg.To = prof.Email
	if err := s.Mail.Send(c.Request.Context(), msg); err != nil {
		slog.Error("test email failed", "project_id", p.ID, "error", err)
		fail(c, 502, "the email provider rejected the message; check BREVO_API_KEY and that EMAIL_FROM is a verified sender", "EMAIL_SEND_FAILED")
		return
	}
	ok(c, 200, gin.H{"sent_to": prof.Email}, "test email sent")
}
