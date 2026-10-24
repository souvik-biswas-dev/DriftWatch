package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/souvik-biswas-dev/driftwatch/internal/auth"
	"github.com/souvik-biswas-dev/driftwatch/internal/store"
)

const (
	stateCookie = "dw_oauth_state"
	stateTTL    = 600

	ghAuthorizeURL = "https://github.com/login/oauth/authorize"
	ghTokenURL     = "https://github.com/login/oauth/access_token"
	ghUserURL      = "https://api.github.com/user"
	ghEmailsURL    = "https://api.github.com/user/emails"
)

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// backendBase is this service's external URL, used for the OAuth redirect_uri.
func (s *Server) backendBase(c *gin.Context) string {
	if s.Cfg.BackendURL != "" {
		return s.Cfg.BackendURL
	}
	scheme := "http"
	if isHTTPS(c.Request) {
		scheme = "https"
	}
	return scheme + "://" + c.Request.Host
}

func (s *Server) oauthRedirectErr(c *gin.Context, code string) {
	c.Redirect(http.StatusFound, strings.TrimRight(s.Cfg.DashboardURL, "/")+"/login?error="+url.QueryEscape(code))
}

// githubLogin bounces the browser to GitHub's consent screen. The `repo` scope
// lets the same token read the user's private compose files later.
func (s *Server) githubLogin(c *gin.Context) {
	if !s.Cfg.OAuthEnabled() {
		fail(c, 503, "GitHub login is not configured", "OAUTH_DISABLED")
		return
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	state := hex.EncodeToString(b)

	// CSRF state round-trips in a short-lived cookie. Secure only over HTTPS so
	// local http://localhost development works in every browser.
	http.SetCookie(c.Writer, &http.Cookie{
		Name: stateCookie, Value: state, Path: "/", MaxAge: stateTTL,
		HttpOnly: true, Secure: isHTTPS(c.Request), SameSite: http.SameSiteLaxMode,
	})
	q := url.Values{
		"client_id":    {s.Cfg.OAuthClientID},
		"redirect_uri": {s.backendBase(c) + "/api/auth/github/callback"},
		"scope":        {"read:user user:email repo"},
		"state":        {state},
		"allow_signup": {"true"},
	}
	c.Redirect(http.StatusFound, ghAuthorizeURL+"?"+q.Encode())
}

// githubCallback finishes the OAuth dance and redirects to the dashboard with
// the session JWT in the URL fragment (never sent to a server, never logged).
func (s *Server) githubCallback(c *gin.Context) {
	if !s.Cfg.OAuthEnabled() {
		fail(c, 503, "GitHub login is not configured", "OAUTH_DISABLED")
		return
	}
	want, _ := c.Cookie(stateCookie)
	got := c.Query("state")
	if want == "" || got == "" || subtle.ConstantTimeCompare([]byte(want), []byte(got)) != 1 {
		s.oauthRedirectErr(c, "state_mismatch")
		return
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: stateCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: isHTTPS(c.Request), SameSite: http.SameSiteLaxMode})

	code := c.Query("code")
	if code == "" {
		s.oauthRedirectErr(c, "missing_code")
		return
	}
	ctx := c.Request.Context()

	accessToken, err := s.exchangeCode(ctx, code, s.backendBase(c)+"/api/auth/github/callback")
	if err != nil {
		slog.Warn("oauth token exchange", "error", err)
		s.oauthRedirectErr(c, "token_exchange_failed")
		return
	}
	prof, err := s.fetchGithubProfile(ctx, accessToken)
	if err != nil {
		slog.Warn("oauth profile fetch", "error", err)
		s.oauthRedirectErr(c, "profile_fetch_failed")
		return
	}
	enc, err := s.Box.Encrypt(accessToken)
	if err != nil {
		s.oauthRedirectErr(c, "encrypt_failed")
		return
	}
	user, err := s.Store.UpsertGithubUser(ctx, store.GithubUser{
		Email: prof.Email, Login: prof.Login, AvatarURL: prof.AvatarURL, TokenEnc: enc, GithubID: prof.ID,
	})
	if err != nil {
		slog.Error("oauth user upsert", "error", err)
		s.oauthRedirectErr(c, "user_upsert_failed")
		return
	}
	tok, _, err := auth.Issue(user.ID, s.Cfg.JWTSecret)
	if err != nil {
		s.oauthRedirectErr(c, "token_sign_failed")
		return
	}
	c.Redirect(http.StatusFound, strings.TrimRight(s.Cfg.DashboardURL, "/")+"/auth/callback#token="+url.QueryEscape(tok))
}

func (s *Server) exchangeCode(ctx context.Context, code, redirectURI string) (string, error) {
	form := url.Values{
		"client_id": {s.Cfg.OAuthClientID}, "client_secret": {s.Cfg.OAuthClientSecret},
		"code": {code}, "redirect_uri": {redirectURI},
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, ghTokenURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out); err != nil {
		return "", err
	}
	if out.AccessToken == "" {
		return "", fmt.Errorf("no access token (%s)", out.Error)
	}
	return out.AccessToken, nil
}

type githubProfile struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	AvatarURL string `json:"avatar_url"`
	Email     string `json:"email"`
}

func (s *Server) fetchGithubProfile(ctx context.Context, token string) (*githubProfile, error) {
	var p githubProfile
	if err := s.githubGet(ctx, ghUserURL, token, &p); err != nil {
		return nil, err
	}
	if p.ID == 0 {
		return nil, errors.New("github returned no user id")
	}
	if p.Email == "" { // private email: use the primary verified address
		var emails []struct {
			Email    string `json:"email"`
			Primary  bool   `json:"primary"`
			Verified bool   `json:"verified"`
		}
		if err := s.githubGet(ctx, ghEmailsURL, token, &emails); err == nil {
			for _, e := range emails {
				if e.Primary && e.Verified {
					p.Email = e.Email
					break
				}
			}
		}
	}
	return &p, nil
}

func (s *Server) githubGet(ctx context.Context, u, token string, out any) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "DriftWatch")
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("github GET %s: status %d", u, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}
