package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

func corsRouter(allowed string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(CORS(allowed))
	r.GET("/x", func(c *gin.Context) { c.String(200, "ok") })
	return r
}

func do(r http.Handler, method, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/x", nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestCORS(t *testing.T) {
	r := corsRouter("https://driftwatch.pages.dev/, http://localhost:5173")
	cases := []struct {
		origin string
		allow  bool
	}{
		{"https://driftwatch.pages.dev", true},
		{"https://247bc5d9.driftwatch.pages.dev", true}, // Pages preview deploy
		{"http://localhost:5173", true},
		{"https://evil.pages.dev", false},
		{"https://driftwatch.pages.dev.evil.com", false},
		{"https://notdriftwatch.pages.dev", false},
	}
	for _, c := range cases {
		got := do(r, "GET", c.origin).Header().Get("Access-Control-Allow-Origin") != ""
		if got != c.allow {
			t.Errorf("origin %s: allowed=%v want %v", c.origin, got, c.allow)
		}
	}
	w := do(r, "OPTIONS", "http://localhost:5173")
	if w.Code != 204 || w.Header().Get("Access-Control-Allow-Headers") == "" {
		t.Errorf("preflight: %d %v", w.Code, w.Header())
	}
}

func TestSanitizeSnapshot(t *testing.T) {
	in := model.LiveSnapshot{Containers: []model.ContainerState{
		{Name: "/web", Ports: []string{"8080:80", "127.0.0.1:8080:80", "0:3000"}, Running: true,
			Restart: "always", Unresolved: []string{"image"}},
		{Name: "  "},
	}}
	out := SanitizeSnapshot(in)
	if len(out.Containers) != 1 {
		t.Fatalf("blank names must be dropped: %+v", out.Containers)
	}
	c := out.Containers[0]
	if c.Name != "web" || c.Env == nil || c.Status != "running" || c.Restart != "" || c.Unresolved != nil {
		t.Errorf("%+v", c)
	}
	if !reflect.DeepEqual(c.Ports, []string{"8080:80/tcp"}) {
		t.Errorf("older-agent ports must be canonicalized: %v", c.Ports)
	}
	if out.CapturedAt == "" {
		t.Error("captured_at defaulted")
	}
}

func TestSanitizeSnapshotCapsContainers(t *testing.T) {
	var in model.LiveSnapshot
	for i := 0; i < maxContainers+50; i++ {
		in.Containers = append(in.Containers, model.ContainerState{Name: "c" + string(rune('a'+i%26)) + time.Duration(i).String()})
	}
	if got := len(SanitizeSnapshot(in).Containers); got != maxContainers {
		t.Fatalf("got %d", got)
	}
}

func TestHashAgentKeyAndFormat(t *testing.T) {
	if HashAgentKey("dw_abc") != HashAgentKey("dw_abc") || HashAgentKey("a") == HashAgentKey("b") {
		t.Fatal("hash must be deterministic and distinct")
	}
	k := newAgentKey()
	if len(k) != 3+48 || k[:3] != "dw_" {
		t.Fatalf("key format: %q", k)
	}
}

func TestLimiter(t *testing.T) {
	l := newLimiter(3, time.Hour)
	for i := 0; i < 3; i++ {
		if !l.allow("ip") {
			t.Fatalf("attempt %d should pass", i)
		}
	}
	if l.allow("ip") {
		t.Fatal("4th attempt must be blocked")
	}
	if !l.allow("other") {
		t.Fatal("limits are per key")
	}
}

func TestUUIDAndRepoValidation(t *testing.T) {
	if !uuidRe.MatchString("3f2b1c4e-1111-4222-8333-444455556666") || uuidRe.MatchString("x") {
		t.Fatal("uuid regex")
	}
	for _, bad := range []string{"../etc", "a/b", "", "a b", "x;y"} {
		if repoPart.MatchString(bad) {
			t.Errorf("repo part %q must be rejected", bad)
		}
	}
}
