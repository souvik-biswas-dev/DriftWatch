export interface Project {
	id: string;
	name: string;
	repo_owner: string;
	repo_name: string;
	repo_branch: string;
	// Legacy field, kept for backward compatibility. The agent-push model no
	// longer uses it — live state comes from the per-project agent.
	docker_host?: string;
	github_token_encrypted: string | null;
	created_at: string;
	updated_at: string;
	// Added by the Go backend (all optional so older payloads still type-check).
	last_scanned_at?: string | null;
	last_agent_seen_at?: string | null;
	agent_connected?: boolean;
	email_alerts?: boolean;
}

export type DriftType =
	| 'env_mismatch'
	| 'image_stale'
	| 'port_changed'
	| 'missing_container'
	| 'extra_container';

export type Severity = 'critical' | 'warning' | 'info';

export interface DriftEvent {
	id: string;
	project_id: string;
	snapshot_id: string;
	drift_type: DriftType;
	container_name: string;
	live_value: string | null;
	declared_value: string | null;
	severity: Severity;
	ai_summary: string | null;
	fix_command: string | null;
	alerted_at: string | null;
	resolved_at: string | null;
	created_at: string;
}

export interface Snapshot {
	id: string;
	project_id: string;
	state_hash: string;
	live_state: unknown;
	declared_state: unknown;
	taken_at: string;
}

export interface User {
	id: string;
	email: string;
	github_login?: string;
	avatar_url?: string;
	// true when the server has Brevo configured and can send alert emails
	email_enabled?: boolean;
}

export interface LoginResponse {
	token: string;
	expires_at: string;
}

export interface ProjectDetail {
	project: Project;
	latest_snapshot: Snapshot | null;
}

export interface CreateProjectInput {
	name: string;
	repo_owner: string;
	repo_name: string;
	repo_branch: string;
	github_token_encrypted?: string | null;
	email_alerts?: boolean;
}

// The create-project response carries a one-time agent_key alongside the
// project. It is shown only once — the user gives it to their agent.
export interface CreateProjectResult {
	project: Project;
	agent_key: string;
}

export interface ApiSuccess<T> {
	data: T;
	message: string;
}

export interface ApiError {
	error: string;
	code: string;
}
