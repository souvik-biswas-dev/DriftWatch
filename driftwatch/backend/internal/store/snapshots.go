package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

// snapshotsKept bounds snapshot growth per project. Snapshots still referenced
// by a drift event are never pruned.
const snapshotsKept = 200

// CreateSnapshot stores a scan input (JSON already redacted) and prunes old
// unreferenced snapshots. Returns the new snapshot id.
func (s *Store) CreateSnapshot(ctx context.Context, projectID, stateHash string, live, declared []byte) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx,
		`INSERT INTO snapshots (project_id, state_hash, live_state, declared_state)
		 VALUES ($1::uuid, $2, $3::jsonb, $4::jsonb) RETURNING id::text`,
		projectID, stateHash, string(live), string(declared)).Scan(&id)
	if err != nil {
		return "", err
	}
	_, _ = s.pool.Exec(ctx,
		`DELETE FROM snapshots s
		  WHERE s.project_id = $1::uuid
		    AND s.taken_at < (SELECT taken_at FROM snapshots WHERE project_id = $1::uuid
		                      ORDER BY taken_at DESC OFFSET $2 LIMIT 1)
		    AND NOT EXISTS (SELECT 1 FROM drift_events d WHERE d.snapshot_id = s.id)`,
		projectID, snapshotsKept)
	return id, nil
}

// LatestSnapshot returns nil, nil when the project has none yet.
func (s *Store) LatestSnapshot(ctx context.Context, projectID string) (*model.Snapshot, error) {
	var sn model.Snapshot
	var live, decl string
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, project_id::text, state_hash, live_state::text, declared_state::text, taken_at
		   FROM snapshots WHERE project_id = $1::uuid ORDER BY taken_at DESC LIMIT 1`,
		projectID).Scan(&sn.ID, &sn.ProjectID, &sn.StateHash, &live, &decl, &sn.TakenAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sn.LiveState, sn.DeclaredState = json.RawMessage(live), json.RawMessage(decl)
	sn.TakenAt = sn.TakenAt.UTC()
	return &sn, nil
}
