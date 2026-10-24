package store

import (
	"context"
	"errors"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

const driftCols = `id::text, project_id::text, snapshot_id::text, drift_type, container_name, subject,
	live_value, declared_value, severity, ai_summary, fix_command,
	alerted_at, resolved_at, resolution, created_at`

func scanDrift(row pgx.Row) (*model.DriftEvent, error) {
	var e model.DriftEvent
	err := row.Scan(&e.ID, &e.ProjectID, &e.SnapshotID, &e.DriftType, &e.ContainerName, &e.Subject,
		&e.LiveValue, &e.DeclaredValue, &e.Severity, &e.AISummary, &e.FixCommand,
		&e.AlertedAt, &e.ResolvedAt, &e.Resolution, &e.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	e.CreatedAt = e.CreatedAt.UTC()
	return &e, nil
}

type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func collectDrifts(ctx context.Context, q queryer, sql string, args ...any) ([]model.DriftEvent, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.DriftEvent{}
	for rows.Next() {
		e, err := scanDrift(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

// ListDrifts returns a project's drift events, open ones first, then newest.
// status is "open", "resolved" or "" (all).
func (s *Store) ListDrifts(ctx context.Context, projectID, status string, limit, offset int) ([]model.DriftEvent, error) {
	where := ""
	switch status {
	case "open":
		where = " AND resolved_at IS NULL"
	case "resolved":
		where = " AND resolved_at IS NOT NULL"
	}
	return collectDrifts(ctx, s.pool,
		`SELECT `+driftCols+` FROM drift_events WHERE project_id = $1::uuid`+where+
			` ORDER BY (resolved_at IS NULL) DESC, created_at DESC LIMIT $2 OFFSET $3`,
		projectID, limit, offset)
}

// DriftByID returns nil, nil when not found.
func (s *Store) DriftByID(ctx context.Context, id string) (*model.DriftEvent, error) {
	return scanDrift(s.pool.QueryRow(ctx, `SELECT `+driftCols+` FROM drift_events WHERE id = $1::uuid`, id))
}

// ResolveManually acknowledges a drift. If the drift is still present at the
// next scan it stays acknowledged (no new event) until its values change or it
// goes away. Resolving an already-resolved event is a no-op.
func (s *Store) ResolveManually(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE drift_events SET resolved_at = now(), resolution = 'manual'
		  WHERE id = $1::uuid AND resolved_at IS NULL`, id)
	return err
}

// SetAnalysis stores the summary/fix on one event. summary may be nil (rule
// based analysis has no AI summary but still has a fix command).
func (s *Store) SetAnalysis(ctx context.Context, id string, summary *string, fix string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE drift_events SET ai_summary = $2, fix_command = $3 WHERE id = $1::uuid`, id, summary, fix)
	return err
}

// MarkAlerted stamps alerted_at on the given events.
func (s *Store) MarkAlerted(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx,
		`UPDATE drift_events SET alerted_at = now() WHERE id::text = ANY($1::text[])`, ids)
	return err
}

// ReconcileResult describes what a reconcile changed.
type ReconcileResult struct {
	Created      []model.DriftEvent // brand-new events (these trigger alerts)
	Open         []model.DriftEvent // every open event afterwards
	AutoResolved int
	Updated      int
}

// Reconcile makes the stored events match the drifts found by the latest scan,
// atomically:
//
//   - a drift with no open event               -> new event (unless acknowledged)
//   - a drift whose open event has other values -> event updated in place
//   - an open event whose drift is gone         -> auto-resolved
//   - an acknowledged event whose drift is gone -> acknowledgement cleared
//
// "Same drift" means the same (container, type, subject). The partial unique
// index on open events makes concurrent scans safe.
func (s *Store) Reconcile(ctx context.Context, projectID, snapshotID string, current []model.Drift) (*ReconcileResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	existing, err := collectDrifts(ctx, tx,
		`SELECT `+driftCols+` FROM drift_events
		  WHERE project_id = $1::uuid AND (resolved_at IS NULL OR resolution = 'manual') FOR UPDATE`, projectID)
	if err != nil {
		return nil, err
	}
	open := map[string]model.DriftEvent{}
	acked := map[string]model.DriftEvent{}
	for _, e := range existing {
		k := e.AsDrift().Key()
		if e.ResolvedAt == nil {
			open[k] = e
		} else {
			acked[k] = e
		}
	}

	cur := append([]model.Drift(nil), current...)
	sort.Slice(cur, func(i, j int) bool { return cur[i].Key() < cur[j].Key() })
	seen := map[string]bool{}
	res := &ReconcileResult{}

	for _, d := range cur {
		k := d.Key()
		seen[k] = true
		if ev, ok := open[k]; ok {
			ed := ev.AsDrift()
			if ed.Live != d.Live || ed.Declared != d.Declared || ed.Severity != d.Severity {
				// Values changed: refresh them and drop the now-stale analysis.
				if _, err := tx.Exec(ctx,
					`UPDATE drift_events SET live_value=$2, declared_value=$3, severity=$4,
					        ai_summary=NULL, fix_command=NULL WHERE id=$1::uuid`,
					ev.ID, d.Live, d.Declared, d.Severity); err != nil {
					return nil, err
				}
				res.Updated++
			}
			continue
		}
		if ev, ok := acked[k]; ok {
			ad := ev.AsDrift()
			if ad.Live == d.Live && ad.Declared == d.Declared {
				continue // acknowledged and unchanged: stay quiet
			}
			if _, err := tx.Exec(ctx, `UPDATE drift_events SET resolution='manual_cleared' WHERE id=$1::uuid`, ev.ID); err != nil {
				return nil, err
			}
		}
		row := tx.QueryRow(ctx,
			`INSERT INTO drift_events (project_id, snapshot_id, drift_type, container_name, subject,
				live_value, declared_value, severity)
			 VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6,$7,$8)
			 ON CONFLICT (project_id, container_name, drift_type, subject) WHERE resolved_at IS NULL DO NOTHING
			 RETURNING `+driftCols,
			projectID, snapshotID, d.Type, d.Container, d.Subject, d.Live, d.Declared, d.Severity)
		ev, err := scanDrift(row)
		if err != nil {
			return nil, err
		}
		if ev != nil {
			res.Created = append(res.Created, *ev)
		}
	}

	for k, ev := range open {
		if seen[k] {
			continue
		}
		if _, err := tx.Exec(ctx,
			`UPDATE drift_events SET resolved_at = now(), resolution = 'auto' WHERE id = $1::uuid`, ev.ID); err != nil {
			return nil, err
		}
		res.AutoResolved++
	}
	for k, ev := range acked {
		if seen[k] {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE drift_events SET resolution='manual_cleared' WHERE id=$1::uuid`, ev.ID); err != nil {
			return nil, err
		}
	}

	res.Open, err = collectDrifts(ctx, tx,
		`SELECT `+driftCols+` FROM drift_events WHERE project_id = $1::uuid AND resolved_at IS NULL ORDER BY created_at`, projectID)
	if err != nil {
		return nil, err
	}
	return res, tx.Commit(ctx)
}
