// Package config loads and validates process configuration from the
// environment (and an optional .env file for local development).
package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the frozen server configuration.
type Config struct {
	Port          string
	DatabaseURL   string
	RedisURL      string
	JWTSecret     string
	EncryptionKey string
	WebhookSecret string
	AllowedOrigin string
	LogLevel      string

	GeminiAPIKey        string
	GeminiModel         string // primary model (default gemini-4-hydrogen)
	GeminiFallbackModel string // tried if the primary fails (default gemini-3.5-flash-lite)
	GeminiAPI           string // "interactions" (default) or "generatecontent"

	// Operator-wide fallbacks; normally blank (per-project values are used).
	GitHubToken       string
	DiscordWebhookURL string

	OAuthClientID     string
	OAuthClientSecret string
	DashboardURL      string
	BackendURL        string

	// ScanInterval is how often every project is re-checked against git.
	ScanInterval time.Duration
	// AgentStaleAfter: an agent silent for longer than this is "disconnected"
	// and its stale cached state is no longer diffed.
	AgentStaleAfter time.Duration

	// Email alerts (Brevo transactional API over HTTPS; SMTP is blocked on free hosts).
	BrevoAPIKey             string
	EmailFrom               string // verified sender address
	EmailFromName           string
	EmailMinSeverity        string // info | warning | critical: lowest severity worth an email
	EmailDailyLimit         int    // all projects together; Brevo's free plan allows 300/day
	EmailProjectHourlyLimit int

	// DBMaxConns caps the Postgres pool. Keep it small on free tiers: Supabase's
	// session pooler allows only a handful of client connections.
	DBMaxConns int

	// Test hooks; empty in production.
	GitHubAPIBase string
	GeminiBase    string
	BrevoBase     string
}

// OAuthEnabled reports whether GitHub sign-in is configured.
func (c *Config) OAuthEnabled() bool { return c.OAuthClientID != "" && c.OAuthClientSecret != "" }

// Load reads configuration. Missing required variables are reported together.
func Load() (*Config, error) {
	LoadDotEnv(".env")

	c := &Config{
		Port:          get("PORT", "8080"),
		DatabaseURL:   os.Getenv("DATABASE_URL"),
		RedisURL:      os.Getenv("REDIS_URL"),
		JWTSecret:     os.Getenv("JWT_SECRET"),
		EncryptionKey: os.Getenv("ENCRYPTION_KEY"),
		WebhookSecret: os.Getenv("WEBHOOK_SECRET"),
		AllowedOrigin: get("ALLOWED_ORIGIN", "http://localhost:5173"),
		LogLevel:      get("LOG_LEVEL", "info"),

		GeminiAPIKey:        os.Getenv("GEMINI_API_KEY"),
		GeminiModel:         get("GEMINI_MODEL", "gemini-4-hydrogen"),
		GeminiFallbackModel: getOrEmpty("GEMINI_FALLBACK_MODEL", "gemini-3.5-flash-lite"),
		GeminiAPI:           strings.ToLower(get("GEMINI_API", "interactions")),

		GitHubToken:       os.Getenv("GITHUB_TOKEN"),
		DiscordWebhookURL: os.Getenv("DISCORD_WEBHOOK_URL"),

		OAuthClientID:     os.Getenv("GITHUB_OAUTH_CLIENT_ID"),
		OAuthClientSecret: os.Getenv("GITHUB_OAUTH_CLIENT_SECRET"),
		DashboardURL:      get("DASHBOARD_URL", "http://localhost:5173"),
		BackendURL:        strings.TrimRight(os.Getenv("BACKEND_URL"), "/"),

		ScanInterval:    dur("SCAN_INTERVAL", 60*time.Second),
		AgentStaleAfter: dur("AGENT_STALE_AFTER", 3*time.Minute),

		BrevoAPIKey:             os.Getenv("BREVO_API_KEY"),
		EmailFrom:               strings.TrimSpace(os.Getenv("EMAIL_FROM")),
		EmailFromName:           get("EMAIL_FROM_NAME", "DriftWatch"),
		EmailMinSeverity:        strings.ToLower(get("EMAIL_MIN_SEVERITY", "warning")),
		EmailDailyLimit:         intVal("EMAIL_DAILY_LIMIT", 200),
		EmailProjectHourlyLimit: intVal("EMAIL_PROJECT_HOURLY_LIMIT", 6),

		DBMaxConns: intVal("DB_MAX_CONNS", 5),

		GitHubAPIBase: os.Getenv("GITHUB_API_BASE"),
		GeminiBase:    os.Getenv("GEMINI_BASE_URL"),
		BrevoBase:     os.Getenv("BREVO_BASE_URL"),
	}
	if c.ScanInterval < 5*time.Second {
		c.ScanInterval = 5 * time.Second
	}
	if _, err := strconv.Atoi(c.Port); err != nil {
		return nil, fmt.Errorf("PORT %q is not a number", c.Port)
	}

	var missing []string
	if c.DatabaseURL == "" {
		missing = append(missing, "DATABASE_URL")
	}
	if c.JWTSecret == "" {
		missing = append(missing, "JWT_SECRET")
	}
	if len(missing) > 0 {
		return nil, errors.New("missing required environment variables: " + strings.Join(missing, ", "))
	}
	return c, nil
}

func get(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// getOrEmpty is like get, but an explicitly empty value (VAR=) disables the setting.
func getOrEmpty(key, fallback string) string {
	if v, set := os.LookupEnv(key); set {
		return strings.TrimSpace(v)
	}
	return fallback
}

func intVal(key string, fallback int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key))); err == nil && n > 0 {
		return n
	}
	return fallback
}

func dur(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d
	}
	if n, err := strconv.Atoi(v); err == nil { // bare number = seconds
		return time.Duration(n) * time.Second
	}
	return fallback
}

// LoadDotEnv reads KEY=VALUE lines from path into the process environment.
// Variables already set in the environment win. A missing file is not an error.
func LoadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		if _, set := os.LookupEnv(k); !set {
			_ = os.Setenv(k, v)
		}
	}
}
