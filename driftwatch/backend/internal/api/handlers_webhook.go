package api

import (
	"crypto/subtle"
	"log/slog"
	"strings"

	"github.com/gin-gonic/gin"
)

type webhookIn struct {
	RepoFullName  string `json:"repo_full_name"`
	Ref           string `json:"ref"`
	HeadCommitSHA string `json:"head_commit_sha"`
}

// webhook is called by the Cloudflare Worker after IT verified GitHub's
// HMAC-SHA256 signature; we trust the worker via the shared-secret header and
// fan a forced scan out to every project tracking the pushed repo/branch.
func (s *Server) webhook(c *gin.Context) {
	if s.Cfg.WebhookSecret == "" {
		fail(c, 503, "webhook not configured", "WEBHOOK_DISABLED")
		return
	}
	if subtle.ConstantTimeCompare([]byte(c.GetHeader("X-DriftWatch-Secret")), []byte(s.Cfg.WebhookSecret)) != 1 {
		fail(c, 401, "invalid webhook secret", "WEBHOOK_AUTH")
		return
	}
	var in webhookIn
	if err := c.ShouldBindJSON(&in); err != nil || in.RepoFullName == "" {
		fail(c, 400, "repo_full_name is required", "VALIDATION_ERROR")
		return
	}
	owner, name, found := strings.Cut(in.RepoFullName, "/")
	if !found || owner == "" || name == "" {
		fail(c, 400, "repo_full_name must be 'owner/name'", "INVALID_REPO")
		return
	}

	ps, err := s.Store.ListProjectsByRepo(c.Request.Context(), owner, name)
	if err != nil {
		fail(c, 500, "lookup failed", "LOOKUP_ERROR")
		return
	}
	pushed := strings.TrimPrefix(in.Ref, "refs/heads/")
	triggered := 0
	for _, p := range ps {
		// A push to another branch can't change this project's declared state.
		if strings.HasPrefix(in.Ref, "refs/heads/") && pushed != p.RepoBranch {
			continue
		}
		if s.Sched.Trigger(p.ID, true) {
			triggered++
		} else {
			s.Sched.Register(p.ID)
			s.Sched.Trigger(p.ID, true)
			triggered++
		}
	}
	slog.Info("webhook", "repo", in.RepoFullName, "ref", in.Ref, "matched", len(ps), "triggered", triggered)
	ok(c, 202, gin.H{"matched": len(ps), "triggered": triggered, "ref": in.Ref}, "scans triggered")
}
