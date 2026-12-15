package api

import (
	"errors"
	"net/mail"
	"strings"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"github.com/souvik-biswas-dev/driftwatch/internal/auth"
	"github.com/souvik-biswas-dev/driftwatch/internal/store"
)

type credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// register and login are the legacy email/password flow; the dashboard signs in
// with GitHub OAuth.
func (s *Server) register(c *gin.Context) {
	if !s.authLimit.allow(c.ClientIP()) {
		fail(c, 429, "too many attempts; try again in a minute", "RATE_LIMITED")
		return
	}
	var in credentials
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, 400, "invalid JSON body", "VALIDATION_ERROR")
		return
	}
	in.Email = strings.TrimSpace(in.Email)
	if _, err := mail.ParseAddress(in.Email); err != nil {
		fail(c, 400, "email: must be a valid email address", "VALIDATION_ERROR")
		return
	}
	if len(in.Password) < 8 || len(in.Password) > 72 { // bcrypt ignores bytes past 72
		fail(c, 400, "password: must be 8-72 characters", "VALIDATION_ERROR")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
	if err != nil {
		fail(c, 500, "could not hash password", "INTERNAL")
		return
	}
	u, err := s.Store.CreateUser(c.Request.Context(), in.Email, string(hash))
	if errors.Is(err, store.ErrEmailTaken) {
		fail(c, 409, "email already registered", "EMAIL_TAKEN")
		return
	}
	if err != nil {
		fail(c, 500, "could not create user", "CREATE_ERROR")
		return
	}
	ok(c, 201, gin.H{"id": u.ID, "email": u.Email}, "user created")
}

func (s *Server) login(c *gin.Context) {
	if !s.authLimit.allow(c.ClientIP()) {
		fail(c, 429, "too many attempts; try again in a minute", "RATE_LIMITED")
		return
	}
	var in credentials
	if err := c.ShouldBindJSON(&in); err != nil || in.Email == "" || in.Password == "" {
		fail(c, 400, "email and password are required", "VALIDATION_ERROR")
		return
	}
	u, err := s.Store.UserByEmail(c.Request.Context(), strings.TrimSpace(in.Email))
	// One generic message so the response never reveals whether an email exists.
	// GitHub-only users have no password and cannot use this route.
	if err != nil || u == nil || u.PasswordHash == "" ||
		bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(in.Password)) != nil {
		fail(c, 401, "invalid credentials", "INVALID_CREDENTIALS")
		return
	}
	tok, exp, err := auth.Issue(u.ID, s.Cfg.JWTSecret)
	if err != nil {
		fail(c, 500, "could not issue token", "INTERNAL")
		return
	}
	ok(c, 200, gin.H{"token": tok, "expires_at": exp.UTC()}, "login successful")
}

func (s *Server) me(c *gin.Context) {
	p, err := s.Store.UserProfile(c.Request.Context(), userID(c))
	if err != nil {
		fail(c, 500, "could not load profile", "INTERNAL")
		return
	}
	if p == nil {
		fail(c, 404, "user not found", "NOT_FOUND")
		return
	}
	// email_enabled tells the dashboard whether this server can send alert emails.
	ok(c, 200, gin.H{
		"id": p.ID, "email": p.Email, "github_login": p.GithubLogin, "avatar_url": p.AvatarURL,
		"email_enabled": s.emailEnabled(),
	}, "")
}
