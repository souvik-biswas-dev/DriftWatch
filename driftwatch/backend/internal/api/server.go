// Package api is the Gin HTTP layer: routing, middleware and handlers.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/souvik-biswas-dev/driftwatch/internal/auth"
	"github.com/souvik-biswas-dev/driftwatch/internal/cache"
	"github.com/souvik-biswas-dev/driftwatch/internal/config"
	"github.com/souvik-biswas-dev/driftwatch/internal/crypto"
	"github.com/souvik-biswas-dev/driftwatch/internal/ghclient"
	"github.com/souvik-biswas-dev/driftwatch/internal/mailer"
	"github.com/souvik-biswas-dev/driftwatch/internal/scheduler"
	"github.com/souvik-biswas-dev/driftwatch/internal/store"
)

// Deps is everything the HTTP layer needs, assembled in cmd/server.
type Deps struct {
	Cfg   *config.Config
	Store *store.Store
	Cache cache.Cache
	Box   *crypto.Box
	Sched *scheduler.Scheduler
	GH    *ghclient.Client
	Mail  *mailer.Client // optional; nil or !Enabled() turns email features off
}

// Server holds handler state.
type Server struct {
	Deps
	authLimit *limiter
	testLimit *limiter // "send test email" per user
	http      *http.Client
}

const uidKey = "uid"

// NewRouter builds the Gin engine.
func NewRouter(d Deps) *gin.Engine {
	s := &Server{Deps: d, authLimit: newLimiter(10, time.Minute), testLimit: newLimiter(3, 10*time.Minute), http: &http.Client{Timeout: 15 * time.Second}}

	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	_ = r.SetTrustedProxies(nil) // we read X-Forwarded-Proto ourselves; don't trust XFF for client IPs
	r.Use(recoverJSON(), requestLog(), CORS(d.Cfg.AllowedOrigin))
	r.RedirectTrailingSlash = false

	r.GET("/", func(c *gin.Context) {
		c.JSON(200, gin.H{"service": "driftwatch-backend", "status": "ok", "docs": "https://github.com/souvik-biswas-dev/driftwatch"})
	})
	r.GET("/health", func(c *gin.Context) { c.JSON(200, gin.H{"status": "ok"}) })
	r.HEAD("/health", func(c *gin.Context) { c.Status(200) })
	r.GET("/status", s.status)

	api := r.Group("/api", maxBody(1<<20))

	// Public.
	api.POST("/auth/register", s.register)
	api.POST("/auth/login", s.login)
	api.GET("/auth/github/login", s.githubLogin)
	api.GET("/auth/github/callback", s.githubCallback)
	api.POST("/webhook/github", s.webhook)

	// Agent ingest: its own auth (agent key) and a larger body limit.
	r.POST("/api/agent/state", maxBody(5<<20), s.agentState)

	// Session-authenticated.
	authed := api.Group("", s.requireAuth())
	authed.GET("/me", s.me)
	authed.POST("/projects", s.createProject)
	authed.GET("/projects", s.listProjects)
	authed.GET("/projects/:id", s.getProject)
	authed.PATCH("/projects/:id", s.updateProject)
	authed.DELETE("/projects/:id", s.deleteProject)
	authed.POST("/projects/:id/test-email", s.testEmail)
	authed.POST("/projects/:id/rotate-agent-key", s.rotateAgentKey)
	authed.POST("/projects/:id/scan", s.scanNow)
	authed.GET("/projects/:id/drifts", s.listDrifts)
	authed.GET("/projects/:id/drifts/:driftId", s.getDrift)
	authed.POST("/projects/:id/drifts/:driftId/resolve", s.resolveDrift)
	authed.GET("/github/repos", s.githubRepos)
	authed.GET("/github/repos/:owner/:repo/branches", s.githubBranches)

	r.NoRoute(func(c *gin.Context) { fail(c, 404, "not found", "NOT_FOUND") })
	return r
}

// ---- envelopes -------------------------------------------------------------

func ok(c *gin.Context, status int, data any, msg string) {
	c.JSON(status, gin.H{"data": data, "message": msg})
}

func fail(c *gin.Context, status int, msg, code string) {
	c.AbortWithStatusJSON(status, gin.H{"error": msg, "code": code})
}

// ---- middleware ---------------------------------------------------------------

func recoverJSON() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("panic in handler", "method", c.Request.Method, "path", c.Request.URL.Path, "panic", rec)
				if !c.Writer.Written() {
					fail(c, 500, "internal server error", "INTERNAL")
				}
			}
		}()
		c.Next()
	}
}

func requestLog() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		if c.Request.URL.Path == "/health" || c.Request.Method == http.MethodOptions {
			return
		}
		slog.Info("request", "method", c.Request.Method, "path", c.Request.URL.Path,
			"status", c.Writer.Status(), "ms", time.Since(start).Milliseconds())
	}
}

func maxBody(n int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, n)
		c.Next()
	}
}

func (s *Server) requireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.GetHeader("Authorization")
		if !strings.HasPrefix(h, "Bearer ") {
			fail(c, 401, "missing or invalid Authorization header", "AUTH_MISSING")
			return
		}
		uid, err := auth.Verify(strings.TrimPrefix(h, "Bearer "), s.Cfg.JWTSecret)
		if err != nil {
			fail(c, 401, "invalid or expired token", "AUTH_INVALID")
			return
		}
		c.Set(uidKey, uid)
		c.Next()
	}
}

func userID(c *gin.Context) string { return c.GetString(uidKey) }

// ---- status ------------------------------------------------------------------

func (s *Server) status(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()
	out := gin.H{"status": "ok", "postgres": "ok", "redis": "ok"}
	code := 200
	var wg sync.WaitGroup
	var pgErr, rdErr error
	wg.Add(2)
	go func() { defer wg.Done(); pgErr = s.Store.Ping(ctx) }()
	go func() { defer wg.Done(); rdErr = s.Cache.Ping(ctx) }()
	wg.Wait()
	if pgErr != nil {
		out["postgres"], out["status"], code = "down", "degraded", 503
	}
	if rdErr != nil {
		out["redis"], out["status"], code = "down", "degraded", 503
	}
	c.JSON(code, out)
}

// ---- tiny in-memory rate limiter (brute-force protection) ------------------------

type limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string][]time.Time
}

func newLimiter(max int, window time.Duration) *limiter {
	return &limiter{max: max, window: window, hits: map[string][]time.Time{}}
}

func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	cut := now.Add(-l.window)
	kept := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.max {
		l.hits[key] = kept
		return false
	}
	l.hits[key] = append(kept, now)
	if len(l.hits) > 10000 { // bound memory
		for k, v := range l.hits {
			if len(v) == 0 || v[len(v)-1].Before(cut) {
				delete(l.hits, k)
			}
		}
	}
	return true
}
