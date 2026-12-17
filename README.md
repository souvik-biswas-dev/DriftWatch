# DriftWatch

[![ci](https://github.com/souvik-biswas-dev/DriftWatch/actions/workflows/ci.yml/badge.svg)](https://github.com/souvik-biswas-dev/DriftWatch/actions/workflows/ci.yml)

**Detects configuration drift between what your servers are actually running (Docker Engine) and what git says they should be running (`docker-compose.yml`). Alerts you, and suggests the fix.**

Live demo: <https://getdriftwatch.pages.dev> · Stack: Go + Gin · SvelteKit · Cloudflare Workers/Pages · Postgres · Redis · Docker · optional Gemini · Brevo email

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

## Why

`docker compose up -d` makes a server match git **once**. After that, anyone can `docker run`, edit a container, change an env var, or forget to redeploy, and nothing tells you the server no longer matches the repo. DriftWatch watches the gap continuously.

## Features

- **Five drift types:** missing container, extra container, stale image, env mismatch, port change (details below).
- **Agent-push architecture:** a small Go agent on your server pushes state over HTTPS with a per-project key. Nothing connects *into* your server; no open ports, no SSH.
- **Fast:** Docker-side changes are seen within ~10 s; `git push` is picked up instantly with the optional webhook worker.
- **Low false positives:** matches containers by compose *service* name; normalizes ports and image references; resolves `${VAR}` from the repo's `.env` and *skips* what it cannot resolve; ignores finished one-shot jobs, profiles and `replicas: 0`.
- **Self-healing records:** drifts auto-resolve when fixed, update in place when values change, and can be acknowledged without coming back.
- **Alerts:** Discord webhook and email (Brevo) for new drifts, plus an "agent offline" email; per-project switch, rate budgets to protect free quotas.
- **Explains the fix:** rule-based fix commands always; optional Gemini summaries, cached by a SHA-256 fingerprint so an identical drift set is analyzed once.
- **Secrets stay secret:** secret-looking env values are redacted everywhere (database, logs, LLM, email); tokens and cached state are AES-256-GCM encrypted.
- **Multi-user:** GitHub sign-in, strict per-user project isolation.
- **Runs free:** Supabase + Upstash + Render + Cloudflare Pages (see the deployment guide).

## Drift types

| Type | Meaning | Severity |
|---|---|---|
| `missing_container` | declared service isn't running (or crashed) | critical |
| `extra_container` | running container not in compose | info |
| `image_stale` | image reference differs (registry/repo/tag/digest) | warning |
| `env_mismatch` | a declared env var is unset or different (one event **per variable**) | critical for keys containing PASSWORD/SECRET/KEY/TOKEN/DATABASE/DB, else warning |
| `port_changed` | a declared published port isn't bound | warning |

## Quick start

Prerequisites: Go 1.22+, Node 20+, Docker, Postgres (Redis optional locally). Full walkthrough with experiments: **[docs/LOCAL_DEVELOPMENT.md](docs/LOCAL_DEVELOPMENT.md)**.

```bash
# backend (migrations run on boot; API on :8080)
cd driftwatch/backend && cp .env.example .env     # set DATABASE_URL and JWT_SECRET at minimum
go mod tidy && go run ./cmd/server

# dashboard (needs GITHUB_OAUTH_* on the backend to sign in)
cd driftwatch/dashboard && npm install && npm run dev

# agent, on the machine that runs Docker (the key is shown once when you create a project)
DRIFTWATCH_URL=http://localhost:8080 DRIFTWATCH_AGENT_KEY=dw_... go run ./cmd/agent
```

Tests: `make test` (race detector on). Deploy: **[docs/FREE_DEPLOYMENT.md](docs/FREE_DEPLOYMENT.md)** (free tier) or **[deploy/README.md](deploy/README.md)** (VPS + Caddy). How it works inside: **[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)**.

## Configuration

Backend (`driftwatch/backend/.env.example` lists everything):

| Variable | Required | Purpose |
|---|---|---|
| `DATABASE_URL` | yes | Postgres (Supabase session pooler or Neon; poolers supported) |
| `JWT_SECRET` | yes | signs session tokens |
| `REDIS_URL` | recommended | Upstash `rediss://…`; empty means an in-memory cache (single instance only) |
| `ENCRYPTION_KEY` | recommended | AES-256-GCM for GitHub tokens and cached live state |
| `GITHUB_OAUTH_CLIENT_ID/SECRET`, `BACKEND_URL`, `DASHBOARD_URL`, `ALLOWED_ORIGIN` | for sign-in | OAuth callback is `${BACKEND_URL}/api/auth/github/callback` |
| `WEBHOOK_SECRET` | optional | shared with the Cloudflare worker |
| `GEMINI_API_KEY`, `GEMINI_MODEL` (`gemini-4-hydrogen`), `GEMINI_FALLBACK_MODEL` (`gemini-3.5-flash-lite`), `GEMINI_API` | optional | AI summaries; rule-based otherwise |
| `BREVO_API_KEY`, `EMAIL_FROM`, `EMAIL_MIN_SEVERITY` (`warning`), `EMAIL_DAILY_LIMIT` (200), `EMAIL_PROJECT_HOURLY_LIMIT` (6) | optional | email alerts through Brevo's HTTPS API |
| `SCAN_INTERVAL` (60s), `AGENT_STALE_AFTER` (3m), `DB_MAX_CONNS` (5), `LOG_LEVEL`, `PORT` | optional | tuning. `AGENT_STALE_AFTER` must exceed the agents' heartbeat |

Agent: `DRIFTWATCH_URL`, `DRIFTWATCH_AGENT_KEY` (required); `DOCKER_HOST`, `DRIFTWATCH_COMPOSE_PROJECT`, `POLL_INTERVAL` (10s), `HEARTBEAT_INTERVAL` (45s).

## API

Responses are `{ "data": …, "message": … }` or `{ "error": …, "code": … }`.

| Method | Path | Auth |
|---|---|---|
| POST | `/api/auth/register`, `/api/auth/login` | none, rate limited |
| GET | `/api/auth/github/login`, `/api/auth/github/callback` | none |
| GET | `/api/me` | JWT |
| POST / GET | `/api/projects` | JWT (create returns `agent_key` once) |
| GET / PATCH / DELETE | `/api/projects/:id` (PATCH: `{"email_alerts": true}`) | JWT, owner only |
| POST | `/api/projects/:id/rotate-agent-key`, `/scan`, `/test-email` | JWT, owner |
| GET | `/api/projects/:id/drifts?status=open\|resolved&limit&offset` | JWT, owner |
| GET / POST | `/api/projects/:id/drifts/:driftId`, `…/resolve` | JWT, owner |
| GET | `/api/github/repos`, `/api/github/repos/:owner/:repo/branches` | JWT (user's OAuth token) |
| POST | `/api/agent/state` | `X-DriftWatch-Agent-Key` |
| POST | `/api/webhook/github` | `X-DriftWatch-Secret` (sent by the worker) |
| GET | `/health`, `/status` | none |

## Repository layout

```
driftwatch/backend/          Go module
  cmd/server  cmd/agent      entry points
  internal/
    api          Gin handlers, CORS, middleware      scheduler   per-project workers: scan, diff, reconcile, alert
    diff         drift engine, redaction, rules      compose     compose parser, ${VAR} interpolation
    ports        canonical port mappings             store       pgx queries + embedded migrations (9)
    ghclient     GitHub API with ETag caching        gemini      Interactions API client + fallback model
    mailer       Brevo client + email templates      discord     webhook alerts (SSRF-safe)
    agent        Docker client + push loop           crypto auth cache config model logx
driftwatch/dashboard/        SvelteKit SPA (Cloudflare Pages)
driftwatch/webhook-worker/   Cloudflare Worker (HMAC-SHA256 verification)
deploy/                      VPS compose + Caddy, agent compose
docs/                        architecture, local development, free deployment
.github/workflows/           CI (vet + race tests) and agent release builds
```

## Quality

65 unit tests across 14 files (race detector in CI); end-to-end checks against real Postgres and Redis with fake Docker, GitHub, Gemini and Brevo servers. Agent binaries for linux/amd64 and arm64 are published automatically when a `v*` tag is pushed.

## Known limits

Single backend instance (workers are in-process). `env_file`, `extends`/`include` and multi-file compose are not analyzed, and variables not present in the repo's `.env` are skipped instead of guessed. Image drift compares references, not registry digests. Docker Compose only (not Kubernetes). The agent forwards container env to the backend (encrypted in cache, redacted in the database), so treat the agent key as a secret and rotate it if leaked.
