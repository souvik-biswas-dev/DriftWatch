package ghclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type fakeGH struct {
	mu       sync.Mutex
	files    map[string]string // path -> content
	etag     string
	requests []string
	conds    int // 304s served
	failAll  bool
}

func (f *fakeGH) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.URL.Path)
	if f.failAll {
		http.Error(w, "boom", 500)
		return
	}
	const prefix = "/repos/o/r/contents/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
		return
	}
	content, ok := f.files[strings.TrimPrefix(r.URL.Path, prefix)]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("If-None-Match") == f.etag {
		f.conds++
		w.WriteHeader(304)
		return
	}
	w.Header().Set("ETag", f.etag)
	_, _ = w.Write([]byte(content))
}

const yml = "services:\n  web:\n    image: nginx:${TAG}\n    environment:\n      A: \"1\"\n"

func TestFetchDeclaredFallbackPathsDotenvAndETag(t *testing.T) {
	f := &fakeGH{etag: `"v1"`, files: map[string]string{"compose.yaml": yml, ".env": "TAG=1.25\n"}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := New(srv.URL, "")
	ctx := context.Background()

	d, stale, err := c.FetchDeclared(ctx, "o", "r", "main", "", "", false)
	if err != nil || stale != nil {
		t.Fatalf("err=%v stale=%v", err, stale)
	}
	if d.Path != "compose.yaml" || len(d.Services) != 1 || d.Services[0].Image != "nginx:1.25" {
		t.Fatalf("must try fallback names and resolve ${TAG} from .env: %+v", d)
	}

	// Second call: both files come back as cheap 304s.
	if _, _, err := c.FetchDeclared(ctx, "o", "r", "main", "", "", false); err != nil {
		t.Fatal(err)
	}
	if f.conds < 2 {
		t.Errorf("expected conditional-request 304s, got %d", f.conds)
	}

	// force bypasses the cache (webhooks).
	before := f.conds
	if _, _, err := c.FetchDeclared(ctx, "o", "r", "main", "", "", true); err != nil {
		t.Fatal(err)
	}
	if f.conds != before {
		t.Error("force must not send If-None-Match")
	}
}

func TestStaleCopyUsedWhenGitHubFails(t *testing.T) {
	f := &fakeGH{etag: `"v1"`, files: map[string]string{"docker-compose.yml": "services:\n  a:\n    image: x:1\n"}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := New(srv.URL, "")
	if _, _, err := c.FetchDeclared(context.Background(), "o", "r", "main", "", "", false); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.failAll = true
	f.mu.Unlock()
	d, stale, err := c.FetchDeclared(context.Background(), "o", "r", "main", "", "", false)
	if err != nil || stale == nil || len(d.Services) != 1 {
		t.Fatalf("a GitHub outage must degrade to the cached copy: d=%+v stale=%v err=%v", d, stale, err)
	}
}

func TestNotFoundAndExplicitPath(t *testing.T) {
	f := &fakeGH{etag: `"v1"`, files: map[string]string{"deploy/stack.yml": "services: {}\n"}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := New(srv.URL, "")
	if _, _, err := c.FetchDeclared(context.Background(), "o", "r", "main", "", "", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if d, _, err := c.FetchDeclared(context.Background(), "o", "r", "main", "deploy/stack.yml", "", false); err != nil || d.Path != "deploy/stack.yml" {
		t.Fatalf("explicit compose_path: %+v %v", d, err)
	}
}
