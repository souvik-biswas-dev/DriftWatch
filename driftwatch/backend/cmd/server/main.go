// Command server is the DriftWatch backend: Gin API + per-project scheduler.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/souvik-biswas-dev/driftwatch/internal/api"
	"github.com/souvik-biswas-dev/driftwatch/internal/cache"
	"github.com/souvik-biswas-dev/driftwatch/internal/config"
	"github.com/souvik-biswas-dev/driftwatch/internal/crypto"
	"github.com/souvik-biswas-dev/driftwatch/internal/discord"
	"github.com/souvik-biswas-dev/driftwatch/internal/gemini"
	"github.com/souvik-biswas-dev/driftwatch/internal/ghclient"
	"github.com/souvik-biswas-dev/driftwatch/internal/logx"
	"github.com/souvik-biswas-dev/driftwatch/internal/mailer"
	"github.com/souvik-biswas-dev/driftwatch/internal/scheduler"
	"github.com/souvik-biswas-dev/driftwatch/internal/store"
)

const shutdownTimeout = 30 * time.Second

func main() {
	cfg, err := config.Load()
	logx.Setup(os.Getenv("LOG_LEVEL"))
	if err != nil {
		slog.Error("invalid configuration", "error", err)
		os.Exit(1)
	}
	if err := run(cfg); err != nil {
		slog.Error("server fatal", "error", err)
		os.Exit(1)
	}
}

func run(cfg *config.Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if !cfg.OAuthEnabled() {
		slog.Warn("GitHub OAuth not configured — set GITHUB_OAUTH_CLIENT_ID and GITHUB_OAUTH_CLIENT_SECRET to enable sign-in")
	}
	box, err := crypto.New(cfg.EncryptionKey)
	if err != nil {
		return err
	}
	if !box.Enabled() {
		slog.Warn("ENCRYPTION_KEY not set — GitHub tokens and cached live state are stored UNENCRYPTED; set it before going multi-user")
	}

	// 1. Migrations first: fail fast if the database is unreachable or incompatible.
	if err := store.Migrate(ctx, cfg.DatabaseURL); err != nil {
		return err
	}
	slog.Info("migrations up to date")

	// 2. Postgres pool.
	db, err := store.Open(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		return err
	}
	defer db.Close()
	slog.Info("postgres connected")

	// 3. Redis (rediss:// enables TLS for Upstash). Without a URL the app falls
	// back to an in-process cache, which is only correct for a single instance.
	var kv cache.Cache
	if cfg.RedisURL != "" {
		kv, err = cache.NewRedis(cfg.RedisURL)
		if err != nil {
			return err
		}
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		perr := kv.Ping(pctx)
		cancel()
		if perr != nil {
			slog.Warn("redis unreachable at boot; continuing (will retry on use)", "error", perr)
		} else {
			slog.Info("redis connected")
		}
	} else {
		slog.Warn("REDIS_URL not set — using an in-memory cache (single instance only)")
		kv = cache.NewMemory()
	}
	defer kv.Close()

	// 4. Integrations. Docker is never contacted from here: agents push state.
	gh := ghclient.New(cfg.GitHubAPIBase, cfg.GitHubToken)
	ai := gemini.New(gemini.Options{
		APIKey: cfg.GeminiAPIKey, Model: cfg.GeminiModel, FallbackModel: cfg.GeminiFallbackModel,
		API: cfg.GeminiAPI, EndpointOverride: cfg.GeminiBase,
	})
	if ai.Enabled() {
		slog.Info("AI analysis enabled", "model", cfg.GeminiModel, "fallback", cfg.GeminiFallbackModel, "api", cfg.GeminiAPI)
	} else {
		slog.Info("AI analysis disabled (no GEMINI_API_KEY); using rule-based analysis")
	}

	mail := mailer.New(mailer.Options{
		APIKey: cfg.BrevoAPIKey, From: cfg.EmailFrom, FromName: cfg.EmailFromName, Endpoint: cfg.BrevoBase,
	})
	if mail.Enabled() {
		slog.Info("email alerts enabled (Brevo)", "from", cfg.EmailFrom, "min_severity", cfg.EmailMinSeverity,
			"daily_limit", cfg.EmailDailyLimit, "project_hourly_limit", cfg.EmailProjectHourlyLimit)
	} else {
		slog.Info("email alerts disabled (set BREVO_API_KEY and EMAIL_FROM to enable)")
	}

	// 5. Scheduler.
	sched := scheduler.New(scheduler.Deps{
		Store: db, Cache: kv, Box: box, GitHub: gh, AI: ai,
		Discord: discord.New(cfg.DiscordWebhookURL), Interval: cfg.ScanInterval, AgentStaleAfter: cfg.AgentStaleAfter,
		Mail: mail, DashboardURL: cfg.DashboardURL, EmailMinSeverity: cfg.EmailMinSeverity,
		EmailDailyLimit: cfg.EmailDailyLimit, EmailProjectHourlyLimit: cfg.EmailProjectHourlyLimit,
	})
	if err := sched.LoadAll(ctx); err != nil {
		slog.Error("load projects", "error", err)
	}
	sched.Start(ctx)

	// 6. HTTP.
	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           api.NewRouter(api.Deps{Cfg: cfg, Store: db, Cache: kv, Box: box, Sched: sched, GH: gh, Mail: mail}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		slog.Info("HTTP server listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	// 7. Optional self-ping so free hosts (Render) don't spin the service down.
	if cfg.BackendURL != "" && strings.HasPrefix(cfg.BackendURL, "http") {
		go keepAlive(ctx, cfg.BackendURL+"/health")
	}

	select {
	case <-ctx.Done():
		slog.Info("shutdown signal received")
	case err := <-errCh:
		return err
	}

	// 8. Graceful shutdown: stop accepting requests, drain scans, close pools.
	sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		slog.Error("http shutdown", "error", err)
	}
	sched.Stop(sctx)
	slog.Info("server stopped cleanly")
	return nil
}

func keepAlive(ctx context.Context, url string) {
	hc := &http.Client{Timeout: 10 * time.Second}
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	slog.Info("keep-alive self-ping enabled", "url", url)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if resp, err := hc.Do(req); err != nil {
				slog.Warn("keep-alive ping failed", "error", err)
			} else {
				resp.Body.Close()
			}
		}
	}
}
