// Package ghclient talks to the GitHub REST API: repo/branch pickers for the
// dashboard and fetching a project's docker-compose file.
//
// Compose fetches use conditional requests (ETag / If-None-Match). A 304 does
// not count against GitHub's rate limit, which is what makes re-checking every
// project every 60 seconds affordable (unauthenticated: 60 req/h, token: 5000).
package ghclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/souvik-biswas-dev/driftwatch/internal/compose"
	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

// DefaultComposePaths are tried in order when a project has no explicit path.
var DefaultComposePaths = []string{"docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml"}

// ErrNotFound means no compose file exists at any candidate path.
var ErrNotFound = errors.New("compose file not found")

// Repo is one entry in the repo picker.
type Repo struct {
	FullName    string `json:"full_name"`
	Name        string `json:"name"`
	Owner       string `json:"owner"`
	Private     bool   `json:"private"`
	Description string `json:"description"`
}

// Branch is one entry in the branch picker.
type Branch struct {
	Name string `json:"name"`
}

// Client is a GitHub API client. Safe for concurrent use.
type Client struct {
	http         *http.Client
	base         string
	defaultToken string

	mu    sync.Mutex
	cache map[string]cached // conditional-request cache
}

type cached struct {
	etag string
	body []byte
	at   time.Time
}

const maxCacheEntries = 2048

// New builds a client. base overrides the API root (tests); defaultToken is the
// operator-wide fallback used when a project has no token of its own.
func New(base, defaultToken string) *Client {
	if base == "" {
		base = "https://api.github.com"
	}
	return &Client{
		http:         &http.Client{Timeout: 20 * time.Second},
		base:         strings.TrimRight(base, "/"),
		defaultToken: defaultToken,
		cache:        map[string]cached{},
	}
}

// ListUserRepos returns every repo the token can access, across all pages.
func (c *Client) ListUserRepos(ctx context.Context, token string) ([]Repo, error) {
	out := []Repo{}
	for page := 1; page <= 20; page++ {
		var raw []struct {
			FullName    string `json:"full_name"`
			Name        string `json:"name"`
			Private     bool   `json:"private"`
			Description string `json:"description"`
			Owner       struct {
				Login string `json:"login"`
			} `json:"owner"`
		}
		path := fmt.Sprintf("/user/repos?sort=updated&per_page=100&page=%d", page)
		if err := c.getJSON(ctx, path, token, &raw); err != nil {
			return nil, err
		}
		for _, r := range raw {
			out = append(out, Repo{FullName: r.FullName, Name: r.Name, Owner: r.Owner.Login, Private: r.Private, Description: r.Description})
		}
		if len(raw) < 100 {
			break
		}
	}
	return out, nil
}

// ListBranches returns all branches of a repo.
func (c *Client) ListBranches(ctx context.Context, owner, repo, token string) ([]Branch, error) {
	out := []Branch{}
	for page := 1; page <= 20; page++ {
		var raw []Branch
		path := fmt.Sprintf("/repos/%s/%s/branches?per_page=100&page=%d", url.PathEscape(owner), url.PathEscape(repo), page)
		if err := c.getJSON(ctx, path, token, &raw); err != nil {
			return nil, err
		}
		out = append(out, raw...)
		if len(raw) < 100 {
			break
		}
	}
	return out, nil
}

// Declared is the parsed compose file plus where it came from.
type Declared struct {
	Services []model.ContainerState
	Path     string
}

// FetchDeclared fetches and parses the project's compose file. When force is
// false, unchanged files are served from the ETag cache (cheap 304). If GitHub
// is unreachable or rate-limited but a previous copy exists, the stale copy is
// returned (with a non-nil staleErr) so scans keep working.
func (c *Client) FetchDeclared(ctx context.Context, owner, repo, branch, composePath, token string, force bool) (d Declared, staleErr error, err error) {
	if token == "" {
		token = c.defaultToken
	}
	paths := DefaultComposePaths
	if composePath != "" {
		paths = []string{strings.TrimPrefix(composePath, "/")}
	}

	var body []byte
	var usedPath string
	for _, p := range paths {
		b, serr, ferr := c.fetchRaw(ctx, owner, repo, branch, p, token, force)
		if errors.Is(ferr, ErrNotFound) {
			continue
		}
		if ferr != nil {
			return Declared{}, nil, ferr
		}
		body, usedPath, staleErr = b, p, serr
		break
	}
	if body == nil {
		return Declared{}, nil, fmt.Errorf("%w in %s/%s@%s (tried %s)", ErrNotFound, owner, repo, branch, strings.Join(paths, ", "))
	}

	// Resolve ${VAR}s from the repo's .env when the compose file needs it.
	var vars map[string]string
	if strings.Contains(string(body), "${") || strings.Contains(string(body), "$") {
		envPath := dirOf(usedPath) + ".env"
		if eb, _, eerr := c.fetchRaw(ctx, owner, repo, branch, envPath, token, force); eerr == nil {
			vars = compose.ParseDotEnv(eb)
		}
	}

	svcs, perr := compose.Parse(body, vars)
	if perr != nil {
		return Declared{}, nil, perr
	}
	return Declared{Services: svcs, Path: usedPath}, staleErr, nil
}

func dirOf(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i+1]
	}
	return ""
}

// fetchRaw GETs a file's raw contents with conditional-request caching.
func (c *Client) fetchRaw(ctx context.Context, owner, repo, branch, path, token string, force bool) (body []byte, staleErr error, err error) {
	escPath := (&url.URL{Path: path}).EscapedPath()
	u := fmt.Sprintf("%s/repos/%s/%s/contents/%s?ref=%s", c.base, url.PathEscape(owner), url.PathEscape(repo), escPath, url.QueryEscape(branch))

	c.mu.Lock()
	prev, havePrev := c.cache[u]
	c.mu.Unlock()
	if force {
		prev, havePrev = cached{}, false
	}

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	setHeaders(req, token)
	req.Header.Set("Accept", "application/vnd.github.raw+json")
	if havePrev {
		req.Header.Set("If-None-Match", prev.etag)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		if havePrev {
			return prev.body, fmt.Errorf("github unreachable, using cached copy: %w", err), nil
		}
		return nil, nil, fmt.Errorf("github: fetch %s: %w", path, err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusNotModified && havePrev:
		return prev.body, nil, nil
	case resp.StatusCode == http.StatusNotFound:
		return nil, nil, ErrNotFound
	case resp.StatusCode == http.StatusOK:
		b, rerr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if rerr != nil {
			return nil, nil, rerr
		}
		c.store(u, cached{etag: resp.Header.Get("ETag"), body: b, at: time.Now()})
		return b, nil, nil
	}

	msg := fmt.Sprintf("github: fetch %s: HTTP %d%s", path, resp.StatusCode, rateLimitNote(resp))
	if havePrev {
		return prev.body, errors.New(msg + " (using cached copy)"), nil
	}
	return nil, nil, errors.New(msg)
}

func rateLimitNote(resp *http.Response) string {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return ""
	}
	if resp.Header.Get("X-RateLimit-Remaining") == "0" {
		return " (rate limited until unix " + resp.Header.Get("X-RateLimit-Reset") + ")"
	}
	return ""
}

func (c *Client) store(key string, e cached) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.cache) >= maxCacheEntries {
		for k := range c.cache { // evict an arbitrary entry
			delete(c.cache, k)
			break
		}
	}
	c.cache[key] = e
}

func (c *Client) getJSON(ctx context.Context, path, token string, out any) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	setHeaders(req, token)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("github GET %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func setHeaders(req *http.Request, token string) {
	req.Header.Set("User-Agent", "DriftWatch")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Accept", "application/vnd.github+json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
}
