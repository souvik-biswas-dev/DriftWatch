package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

// ErrEmailTaken is returned when registering an email that already exists.
var ErrEmailTaken = errors.New("email already registered")

// CreateUser inserts an email/password (legacy) account.
func (s *Store) CreateUser(ctx context.Context, email, passwordHash string) (*model.User, error) {
	var u model.User
	err := s.pool.QueryRow(ctx,
		`INSERT INTO users (email, password_hash) VALUES ($1, $2)
		 RETURNING id::text, email, COALESCE(password_hash, '')`,
		email, passwordHash).Scan(&u.ID, &u.Email, &u.PasswordHash)
	if IsUniqueViolation(err, "") {
		return nil, ErrEmailTaken
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// UserByEmail returns nil, nil when there is no such user.
func (s *Store) UserByEmail(ctx context.Context, email string) (*model.User, error) {
	var u model.User
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, email, COALESCE(password_hash, '') FROM users WHERE email = $1 AND email <> ''`,
		email).Scan(&u.ID, &u.Email, &u.PasswordHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &u, err
}

// GithubUser is the data stored for a GitHub-authenticated account.
type GithubUser struct {
	Email, Login, AvatarURL, TokenEnc string
	GithubID                          int64
}

// UpsertGithubUser creates or refreshes the account for a GitHub identity.
// The encrypted OAuth token is refreshed on every login.
func (s *Store) UpsertGithubUser(ctx context.Context, g GithubUser) (*model.Profile, error) {
	const q = `INSERT INTO users (email, github_id, github_login, avatar_url, github_token_encrypted)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (github_id) WHERE github_id IS NOT NULL
		DO UPDATE SET email = EXCLUDED.email, github_login = EXCLUDED.github_login,
			avatar_url = EXCLUDED.avatar_url, github_token_encrypted = EXCLUDED.github_token_encrypted
		RETURNING id::text, email, github_login, avatar_url`
	var p model.Profile
	run := func(email string) error {
		return s.pool.QueryRow(ctx, q, email, g.GithubID, g.Login, g.AvatarURL, g.TokenEnc).
			Scan(&p.ID, &p.Email, &p.GithubLogin, &p.AvatarURL)
	}
	err := run(g.Email)
	if g.Email != "" && IsUniqueViolation(err, "idx_users_email") {
		// The email belongs to a different (legacy) account. Never link them
		// automatically; sign in without storing the email.
		err = run("")
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// UserGithubToken returns the encrypted OAuth token ("" when none).
func (s *Store) UserGithubToken(ctx context.Context, userID string) (string, error) {
	var tok string
	err := s.pool.QueryRow(ctx, `SELECT github_token_encrypted FROM users WHERE id = $1::uuid`, userID).Scan(&tok)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return tok, err
}

// UserProfile returns nil, nil when the user does not exist.
func (s *Store) UserProfile(ctx context.Context, userID string) (*model.Profile, error) {
	var p model.Profile
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, email, github_login, avatar_url FROM users WHERE id = $1::uuid`,
		userID).Scan(&p.ID, &p.Email, &p.GithubLogin, &p.AvatarURL)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &p, err
}
