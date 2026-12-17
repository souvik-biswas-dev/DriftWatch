# Architecture

DriftWatch answers one question continuously: **does what is running on my server match what git says should be running?**

```
 your server                         DriftWatch backend (Go + Gin)                        GitHub
┌──────────────┐   HTTPS push   ┌───────────────────────────────────────┐   ETag     ┌─────────────┐
│ Docker       │───────────────▶│ POST /api/agent/state  (project key)  │◀──────────▶│ compose file │
│ + agent (Go) │ on change +    │   ▼ live state → Redis (AES-GCM)      │   fetch    └──────┬──────┘
└──────────────┘ heartbeat      │ scheduler: one goroutine per project  │                   │ push
   no inbound ports             │   diff → reconcile → analyze → alert  │            ┌──────┴───────┐
                                └───────┬─────────────┬─────────────────┘            │ Cloudflare   │
                                 Postgres│      Discord / email (Brevo)              │ Worker       │
                                        ▼                                           │ HMAC-SHA256  │
                                  SvelteKit dashboard (Cloudflare Pages)            └──────────────┘
```

## Components

| Component | Language | Responsibility |
|---|---|---|
| **Agent** (`cmd/agent`) | Go, single static binary (~8 MB) | Reads Docker through the local socket, pushes container state over HTTPS. Never accepts inbound connections. |
| **Backend** (`cmd/server`) | Go + Gin (~19 MB binary) | Ingest, scheduler, diff engine, REST API, OAuth, alerts. |
| **Dashboard** | SvelteKit SPA on Cloudflare Pages | Projects, drift timeline, acknowledge, email toggle. |
| **Webhook worker** | TypeScript on Cloudflare Workers | Verifies GitHub's HMAC-SHA256 signature, forwards to the backend for instant scans on `git push`. |
| **Postgres** | Supabase / Neon / any | Users, projects, snapshots, drift events. |
| **Redis** | Upstash / any | Live-state cache, scan-hash gate, LLM result cache, email budgets. Falls back to memory if absent. |

## End-to-end flow

1. **Collect.** Every 10 s the agent lists all containers (`/containers/json?all=1`) and inspects each one (8 in parallel). It reports the *compose service name* (the `com.docker.compose.service` label), image, env, published ports, running state and exit code. It skips itself (`driftwatch.ignore` label) and can be limited to one compose project.
2. **Push.** The agent pushes when the state hash changed, plus a heartbeat (45 s default). Failures back off 1 s → 30 s. Auth: `X-DriftWatch-Agent-Key`; only the SHA-256 of the key is stored server-side.
3. **Ingest.** The backend sanitizes the snapshot (size caps, canonical ports), stores it encrypted in Redis (24 h TTL, in-memory fallback) and triggers that project's scan.
4. **Schedule.** Each project has its own goroutine: a ticker (`SCAN_INTERVAL`) plus a trigger channel of capacity 1, so bursts coalesce and scans of one project never overlap. First scans are staggered to avoid a thundering herd after restart.
5. **Fetch declared state.** `docker-compose.yml` (or `compose.yml`, `.yaml`, or an explicit path) is fetched from GitHub with `If-None-Match`; a 304 costs no rate limit. Token order: project token → owner's OAuth token → anonymous. On GitHub errors the last good copy is used.
6. **Parse.** YAML is read as raw nodes (anchors and `<<` merges resolved, no type coercion), `${VAR}` is interpolated from the repo's `.env`; anything that cannot be resolved is marked *unresolved* and **skipped** rather than guessed. Profiles and `replicas: 0` are ignored.
7. **Gate.** `SHA-256(canonical(live) + canonical(declared))`, excluding timestamps. Unchanged hash → scan ends without touching the database.
8. **Diff.** Deterministic rules produce five drift types (below).
9. **Reconcile** (one transaction). Each drift is identified by *(container, type, subject)*: new → insert, changed → update in place, gone → auto-resolve. A partial unique index on open events guarantees no duplicates, even if two scans race.
10. **Analyze.** Open drifts get a fix command and summary: rule-based by default; Gemini when configured. Results are cached by `SHA-256(drift set)`, so an identical set is never sent to the LLM twice.
11. **Alert.** Only *new* drifts alert: Discord webhook and/or email to the project owner. Budgets cap email at 6 per project per hour and 200 per day.
12. **Display.** The dashboard reads events and the latest snapshot; users can acknowledge a drift.

Detection latency: a Docker-side change is seen by the agent within ~10 s and scanned immediately. A git-side change arrives instantly through the webhook worker, or at the next agent push or scheduled scan without it.

## Drift types

| Type | Meaning | Severity |
|---|---|---|
| `missing_container` | declared service not running (a clean exit 0 of a service without `restart: always/unless-stopped` is treated as a finished job) | critical |
| `extra_container` | running container not in the compose file | info |
| `image_stale` | image reference differs (registry, repo, tag or digest; `nginx` equals `docker.io/library/nginx:latest`) | warning |
| `env_mismatch` | a declared env var is unset or different; one event per variable | critical for PASSWORD/SECRET/KEY/TOKEN/DATABASE/DB, else warning |
| `port_changed` | a declared published port is not bound (host IP, ranges, protocol and long syntax are normalized) | warning |

## Data model

`users` (GitHub identity, encrypted OAuth token) → `projects` (repo, branch, hashed agent key, encrypted token, Discord URL, `email_alerts`, last scan / last agent seen) → `snapshots` (redacted live + declared state per change, pruned to the latest 200 unless referenced) → `drift_events` (open or resolved; resolution `auto`, `manual` or `manual_cleared`). Nine embedded migrations run on boot inside advisory-locked transactions and are compatible with golang-migrate's `schema_migrations` table.

## Security model

- Agent keys: 192 random bits, shown once, only the hash stored; rotation endpoint.
- Sessions: HS256 JWT (algorithm pinned, issuer checked); GitHub OAuth with a CSRF `state` cookie.
- Tenant isolation: every project and drift route checks ownership; another user's id returns 404.
- Secrets: GitHub tokens and cached live state encrypted with AES-256-GCM; secret-looking env values (and URLs with credentials) are redacted before they reach Postgres, logs, the LLM or email.
- SSRF: Discord webhooks must be `https://discord.com/api/webhooks/...`; repo, branch and path inputs are validated.
- Email is sent only to the verified account email, never to arbitrary addresses.
- Rate limits on login and on test emails; request body limits; CORS allow-list.

## Reliability decisions

- **Agent-push** instead of the server reaching into Docker: works behind NAT and firewalls and needs no open port or SSH access.
- **Stale detection:** an agent silent for `AGENT_STALE_AFTER` stops being diffed and triggers one offline email per outage, after a grace period so a backend restart doesn't cause false alarms.
- **Graceful shutdown:** HTTP drains, workers finish in-flight scans, pools close.
- **Degradation:** no Redis → in-memory cache; GitHub down → last good compose; LLM down → rule-based analysis; Gemini primary model failing → fallback model.

## Known limits

Single backend instance (workers are in-process; two instances would double-alert, though the unique index keeps the data correct); `env_file`, `extends`/`include` and multi-file compose are not analyzed; image drift compares references, not registry digests; Docker Compose only, not Kubernetes.
