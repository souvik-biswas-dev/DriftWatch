-- Drift lifecycle + agent heartbeat.
--
-- * subject      : disambiguates several drifts of one type on one container
--                  (the env var name for env_mismatch).
-- * resolution   : how an event was closed: 'auto' (drift went away), 'manual'
--                  (acknowledged while still present), 'manual_cleared'
--                  (acknowledged drift later went away).
-- * unique index : at most one OPEN event per (project, container, type,
--                  subject), so concurrent scans can never create duplicates.
ALTER TABLE drift_events ADD COLUMN IF NOT EXISTS subject TEXT NOT NULL DEFAULT '';
ALTER TABLE drift_events ADD COLUMN IF NOT EXISTS resolution TEXT
    CHECK (resolution IN ('auto', 'manual', 'manual_cleared'));

-- Every event resolved before this migration was resolved by hand and its drift
-- state is unknown; mark them cleared so they never suppress a fresh event.
UPDATE drift_events SET resolution = 'manual_cleared'
 WHERE resolved_at IS NOT NULL AND resolution IS NULL;

-- Older builds could pile up duplicate open events. Keep the newest per key.
WITH ranked AS (
    SELECT id, row_number() OVER (
               PARTITION BY project_id, container_name, drift_type, subject
               ORDER BY created_at DESC) AS rn
      FROM drift_events
     WHERE resolved_at IS NULL
)
UPDATE drift_events
   SET resolved_at = now(), resolution = 'auto'
 WHERE id IN (SELECT id FROM ranked WHERE rn > 1);

CREATE UNIQUE INDEX IF NOT EXISTS idx_drift_open_key
    ON drift_events (project_id, container_name, drift_type, subject)
 WHERE resolved_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_snapshots_project_taken
    ON snapshots (project_id, taken_at DESC);

ALTER TABLE projects ADD COLUMN IF NOT EXISTS last_agent_seen_at TIMESTAMPTZ;
-- Optional path of the compose file inside the repo (blank = auto-detect
-- docker-compose.yml / docker-compose.yaml / compose.yml / compose.yaml).
ALTER TABLE projects ADD COLUMN IF NOT EXISTS compose_path TEXT NOT NULL DEFAULT '';
