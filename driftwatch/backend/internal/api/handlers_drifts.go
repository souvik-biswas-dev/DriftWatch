package api

import (
	"strconv"

	"github.com/gin-gonic/gin"
)

func (s *Server) listDrifts(c *gin.Context) {
	p := s.ownedProject(c)
	if p == nil {
		return
	}
	status := c.Query("status") // open | resolved | (all)
	if status != "" && status != "open" && status != "resolved" {
		fail(c, 400, "status must be open or resolved", "VALIDATION_ERROR")
		return
	}
	limit := clampInt(c.Query("limit"), 50, 1, 200)
	offset := clampInt(c.Query("offset"), 0, 0, 100000)

	ds, err := s.Store.ListDrifts(c.Request.Context(), p.ID, status, limit, offset)
	if err != nil {
		fail(c, 500, "could not list drift events", "LIST_ERROR")
		return
	}
	ok(c, 200, ds, "")
}

// driftFor loads :driftId and requires it to belong to the (already owned)
// project; a cross-project id reads as "not found", never as someone's data.
func (s *Server) driftFor(c *gin.Context, projectID string) (id string, found bool) {
	id = c.Param("driftId")
	if !uuidRe.MatchString(id) {
		fail(c, 400, "invalid drift id", "INVALID_ID")
		return "", false
	}
	d, err := s.Store.DriftByID(c.Request.Context(), id)
	if err != nil {
		fail(c, 500, "could not load drift event", "INTERNAL")
		return "", false
	}
	if d == nil || d.ProjectID != projectID {
		fail(c, 404, "drift event not found", "NOT_FOUND")
		return "", false
	}
	c.Set("drift", d)
	return id, true
}

func (s *Server) getDrift(c *gin.Context) {
	p := s.ownedProject(c)
	if p == nil {
		return
	}
	if _, found := s.driftFor(c, p.ID); !found {
		return
	}
	d, _ := c.Get("drift")
	ok(c, 200, d, "")
}

func (s *Server) resolveDrift(c *gin.Context) {
	p := s.ownedProject(c)
	if p == nil {
		return
	}
	id, found := s.driftFor(c, p.ID)
	if !found {
		return
	}
	if err := s.Store.ResolveManually(c.Request.Context(), id); err != nil {
		fail(c, 500, "could not resolve drift event", "UPDATE_ERROR")
		return
	}
	ok(c, 200, nil, "drift event resolved")
}

func clampInt(s string, def, lo, hi int) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}
