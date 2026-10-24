package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
	"github.com/souvik-biswas-dev/driftwatch/internal/ports"
)

const maxContainers = 500

// agentState ingests a live Docker snapshot pushed by a project's agent. The
// agent runs on the user's own host, so the backend never connects into their
// Docker daemon. Authenticated by the per-project agent key.
func (s *Server) agentState(c *gin.Context) {
	key := c.GetHeader(AgentKeyHeader)
	if key == "" {
		fail(c, 401, "missing agent key", "NO_AGENT_KEY")
		return
	}
	p, err := s.Store.ProjectByAgentKeyHash(c.Request.Context(), HashAgentKey(key))
	if err != nil {
		fail(c, 500, "lookup failed", "DB_ERROR")
		return
	}
	if p == nil {
		fail(c, 401, "invalid agent key", "BAD_AGENT_KEY")
		return
	}

	var snap model.LiveSnapshot
	if err := c.ShouldBindJSON(&snap); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			fail(c, 413, "snapshot too large", "BODY_TOO_LARGE")
			return
		}
		fail(c, 400, "invalid JSON body", "INVALID_BODY")
		return
	}
	snap = SanitizeSnapshot(snap)

	if err := s.Sched.Ingest(c.Request.Context(), p.ID, snap); err != nil {
		slog.Error("agent ingest", "project_id", p.ID, "error", err)
		fail(c, 500, "could not store state", "INGEST_ERROR")
		return
	}
	ok(c, 202, gin.H{"project_id": p.ID}, "state accepted")
}

// SanitizeSnapshot makes agent input safe and canonical: bounded size, trimmed
// names, normalized ports (older agents sent "8080:80" / "0:3000"), no nil maps.
// Deliberately permissive otherwise, so an older agent is never locked out.
func SanitizeSnapshot(in model.LiveSnapshot) model.LiveSnapshot {
	if in.CapturedAt == "" {
		in.CapturedAt = time.Now().UTC().Format(time.RFC3339)
	}
	out := make([]model.ContainerState, 0, len(in.Containers))
	for _, cs := range in.Containers {
		cs.Name = strings.TrimSpace(strings.TrimPrefix(cs.Name, "/"))
		if cs.Name == "" {
			continue
		}
		if cs.Env == nil {
			cs.Env = map[string]string{}
		}
		cs.Ports = ports.Normalize(cs.Ports)
		cs.Unresolved, cs.Restart = nil, "" // declared-only fields are never trusted from agents
		if cs.Status == "" && cs.Running {
			cs.Status = "running"
		}
		out = append(out, cs)
		if len(out) == maxContainers {
			break
		}
	}
	in.Containers = out
	return in
}
