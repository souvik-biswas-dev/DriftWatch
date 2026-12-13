package config

import (
	"os"
	"testing"
	"time"
)

func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"DATABASE_URL", "JWT_SECRET", "PORT", "GEMINI_MODEL", "GEMINI_FALLBACK_MODEL", "GEMINI_API",
		"DB_MAX_CONNS", "SCAN_INTERVAL", "AGENT_STALE_AFTER", "BACKEND_URL"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("JWT_SECRET", "s")
}

func TestDefaults(t *testing.T) {
	clearEnv(t)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.GeminiModel != "gemini-4-hydrogen" || c.GeminiFallbackModel != "gemini-3.5-flash-lite" || c.GeminiAPI != "interactions" {
		t.Errorf("gemini defaults: %+v", c)
	}
	if c.DBMaxConns != 5 || c.ScanInterval != 60*time.Second || c.AgentStaleAfter != 3*time.Minute || c.Port != "8080" {
		t.Errorf("defaults: %+v", c)
	}
}

func TestOverridesAndFallbackCanBeDisabled(t *testing.T) {
	clearEnv(t)
	t.Setenv("GEMINI_MODEL", "gemini-3.8-flash")
	t.Setenv("GEMINI_FALLBACK_MODEL", "") // explicitly empty => disabled
	t.Setenv("GEMINI_API", "GenerateContent")
	t.Setenv("DB_MAX_CONNS", "3")
	t.Setenv("SCAN_INTERVAL", "5m")
	t.Setenv("AGENT_STALE_AFTER", "300") // bare number = seconds
	t.Setenv("BACKEND_URL", "https://api.example.com/")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.GeminiModel != "gemini-3.8-flash" || c.GeminiFallbackModel != "" || c.GeminiAPI != "generatecontent" {
		t.Errorf("%+v", c)
	}
	if c.DBMaxConns != 3 || c.ScanInterval != 5*time.Minute || c.AgentStaleAfter != 5*time.Minute || c.BackendURL != "https://api.example.com" {
		t.Errorf("%+v", c)
	}
}

func TestRequiredAndInvalid(t *testing.T) {
	clearEnv(t)
	os.Unsetenv("JWT_SECRET")
	t.Setenv("JWT_SECRET", "")
	if _, err := Load(); err == nil {
		t.Fatal("missing JWT_SECRET must fail")
	}
	clearEnv(t)
	t.Setenv("PORT", "abc")
	if _, err := Load(); err == nil {
		t.Fatal("non-numeric PORT must fail")
	}
	clearEnv(t)
	t.Setenv("SCAN_INTERVAL", "1s")
	if c, _ := Load(); c.ScanInterval != 5*time.Second {
		t.Fatalf("scan interval floor: %v", c.ScanInterval)
	}
}
