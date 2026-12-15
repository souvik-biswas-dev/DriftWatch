package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

const projectCols = `id::text, name, repo_owner, repo_name, repo_branch, compose_path,
	github_token_encrypted, agent_key_hash, discord_webhook_url,
	created_at, updated_at, user_id::text, last_scanned_at, last_agent_seen_at, email_alerts`

func scanProject(row pgx.Row) (*model.Project, error) {
	var p model.Project
	err := row.Scan(&p.ID, &p.Name, &p.RepoOwner, &p.RepoName, &p.RepoBranch, &p.ComposePath,
		&p.GithubTokenEnc, &p.AgentKeyHash, &p.DiscordWebhookURL,
		&p.CreatedAt, &p.UpdatedAt, &p.UserID, &p.LastScannedAt, &p.LastAgentSeenAt, &p.EmailAlerts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.CreatedAt, p.UpdatedAt = p.CreatedAt.UTC(), p.UpdatedAt.UTC()
	return &p, nil
}

func (s *Store) queryProjects(ctx context.Context, sql string, args ...any) ([]model.Project, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// NewProject carries everything needed to create a project in one INSERT.
type NewProject struct {
	Name, RepoOwner, RepoName, RepoBranch, ComposePath string
	GithubTokenEnc                                     *string
	DiscordWebhookURL                                  string
	AgentKeyHash                                       string
	UserID                                             string
	EmailAlerts                                        bool
}

// CreateProject inserts a project (token, webhook and agent-key hash included).
func (s *Store) CreateProject(ctx context.Context, n NewProject) (*model.Project, error) {
	return scanProject(s.pool.QueryRow(ctx,
		`INSERT INTO projects (name, repo_owner, repo_name, repo_branch, compose_path,
			github_token_encrypted, discord_webhook_url, agent_key_hash, user_id, docker_host, email_alerts)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::uuid,'',$10)
		 RETURNING `+projectCols,
		n.Name, n.RepoOwner, n.RepoName, n.RepoBranch, n.ComposePath,
		n.GithubTokenEnc, n.DiscordWebhookURL, n.AgentKeyHash, n.UserID, n.EmailAlerts))
}

// ProjectByID is an UNSCOPED lookup for the scheduler and webhook. HTTP
// handlers must use ProjectForUser.
func (s *Store) ProjectByID(ctx context.Context, id string) (*model.Project, error) {
	return scanProject(s.pool.QueryRow(ctx, `SELECT `+projectCols+` FROM projects WHERE id = $1::uuid`, id))
}

// ProjectForUser returns the project only if the user owns it.
func (s *Store) ProjectForUser(ctx context.Context, id, userID string) (*model.Project, error) {
	return scanProject(s.pool.QueryRow(ctx,
		`SELECT `+projectCols+` FROM projects WHERE id = $1::uuid AND user_id = $2::uuid`, id, userID))
}

// ListAllProjects is for the scheduler's boot-time registration only.
func (s *Store) ListAllProjects(ctx context.Context) ([]model.Project, error) {
	return s.queryProjects(ctx, `SELECT `+projectCols+` FROM projects ORDER BY created_at DESC`)
}

// ListProjectsForUser lists a user's projects, newest first.
func (s *Store) ListProjectsForUser(ctx context.Context, userID string) ([]model.Project, error) {
	return s.queryProjects(ctx,
		`SELECT `+projectCols+` FROM projects WHERE user_id = $1::uuid ORDER BY created_at DESC`, userID)
}

// ListProjectsByRepo finds every project tracking a repo (webhook fan-out).
func (s *Store) ListProjectsByRepo(ctx context.Context, owner, name string) ([]model.Project, error) {
	return s.queryProjects(ctx,
		`SELECT `+projectCols+` FROM projects WHERE lower(repo_owner) = lower($1) AND lower(repo_name) = lower($2)`,
		owner, name)
}

// DeleteProjectForUser returns the number of rows deleted (0 = not the user's).
func (s *Store) DeleteProjectForUser(ctx context.Context, id, userID string) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM projects WHERE id = $1::uuid AND user_id = $2::uuid`, id, userID)
	return tag.RowsAffected(), err
}

// SetAgentKeyHash replaces a project's agent key (rotation). 0 rows = not the user's.
func (s *Store) SetAgentKeyHash(ctx context.Context, id, userID, hash string) (int64, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE projects SET agent_key_hash = $3, updated_at = now() WHERE id = $1::uuid AND user_id = $2::uuid`,
		id, userID, hash)
	return tag.RowsAffected(), err
}

// ProjectByAgentKeyHash authenticates an agent by the hash of its key.
func (s *Store) ProjectByAgentKeyHash(ctx context.Context, hash string) (*model.Project, error) {
	if hash == "" {
		return nil, nil
	}
	return scanProject(s.pool.QueryRow(ctx, `SELECT `+projectCols+` FROM projects WHERE agent_key_hash = $1`, hash))
}

// TouchAgentSeen records an agent heartbeat.
func (s *Store) TouchAgentSeen(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE projects SET last_agent_seen_at = now() WHERE id = $1::uuid`, id)
	return err
}

// TouchScanned records a completed scan.
func (s *Store) TouchScanned(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE projects SET last_scanned_at = now() WHERE id = $1::uuid`, id)
	return err
}

// SetEmailAlerts toggles email alerts. 0 rows = not the user's project.
func (s *Store) SetEmailAlerts(ctx context.Context, id, userID string, on bool) (int64, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE projects SET email_alerts = $3, updated_at = now() WHERE id = $1::uuid AND user_id = $2::uuid`,
		id, userID, on)
	return tag.RowsAffected(), err
}
