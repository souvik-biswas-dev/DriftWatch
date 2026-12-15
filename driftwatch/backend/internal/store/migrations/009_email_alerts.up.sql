-- Per-project opt-in for email alerts (sent to the project owner's account email).
-- Existing projects stay opted OUT: nobody starts receiving mail after an upgrade.
ALTER TABLE projects ADD COLUMN IF NOT EXISTS email_alerts BOOLEAN NOT NULL DEFAULT false;
