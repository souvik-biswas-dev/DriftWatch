# Free deployment guide

Run DriftWatch for $0: **Supabase** (Postgres) + **Upstash** (Redis) + **Render** (backend) + **Cloudflare Pages**
(dashboard), with the agent on your own server. Free-tier terms change often; they were last checked in Dec 2026, so
re-check each provider's pricing page.

### What is free and "always up"? (honest answer)
Nothing free is guaranteed always-up. Best practical choice: **Render free**. It sleeps after 15 min without
*inbound* traffic (≈1 min cold start), 750 free hours/month cover one service all month, and your agent
pushes at least every 2 min plus the backend self-pings, so it stays awake in practice. It may be restarted
at any time; nothing is lost (state is in Supabase/Upstash, the agent re-pushes). Guaranteed always-on:
Render Starter ($7/mo). Oracle Cloud Always Free VMs can be reclaimed when idle; Fly.io/Railway/Koyeb have no
usable free compute for new accounts. Free-tier terms change — re-check the provider pages.

### 1. Postgres on Supabase
Create a project (region near your Render region). **Connect → Session pooler** connection string (IPv4)
→ `DATABASE_URL` (put your DB password in). Use Supabase instead of Neon: Neon's free plan allows 100
compute-hours/month and suspends after 5 idle minutes, but this app queries continuously, so it never idles.

### 2. Redis on Upstash
Create a database (same region). Copy the `rediss://default:<password>@<host>:6379` URL → `REDIS_URL`.
With the free-tier profile below, usage is roughly 80K commands/month per project (free quota: 500K).

### 3. Push the repo to GitHub
`cd driftwatch/backend && go mod tidy`, commit `go.sum`, push the whole repo (private is fine).

### 4. Backend on Render
New → **Web Service** → your repo.
- Runtime **Docker**, **Root Directory** `driftwatch/backend`, Dockerfile `./Dockerfile`
- Instance type **Free**, Health check path `/health`
- Environment: paste `driftwatch/backend/.env.render.example` ("Add from .env"), fill the blanks:
  `DATABASE_URL`, `REDIS_URL`, `JWT_SECRET`, `ENCRYPTION_KEY`, `BACKEND_URL=https://<service>.onrender.com`,
  `SCAN_INTERVAL=5m`, `AGENT_STALE_AFTER=5m`, plus the OAuth values from step 5.
- `BACKEND_URL` also switches on the 10-minute self-ping.
Logs should show migrations 1–8 and "HTTP server listening"; `curl https://<service>.onrender.com/status`.

### 5. GitHub OAuth App (production)
Homepage = your Pages URL; callback = `https://<service>.onrender.com/api/auth/github/callback`.
Put the Client ID/Secret into Render. (Create the Render service first so you know its URL.)

### 6. Frontend on Cloudflare Pages
Workers & Pages → Create → Pages → Connect to Git.
| Setting | Value |
|---|---|
| Root directory | `driftwatch/dashboard` |
| Build command | `npm run build` |
| Build output directory | `.svelte-kit/cloudflare` |
| Env var (Production **and** Preview) | `VITE_API_BASE_URL=https://<service>.onrender.com` (no trailing slash) |
If the build complains about the Node version, also set `NODE_VERSION=20`.
`VITE_API_BASE_URL` is baked in at build time — changing it needs a redeploy.

### 7. Close the loop
Put the `*.pages.dev` URL into Render's `DASHBOARD_URL` and `ALLOWED_ORIGIN`, then redeploy the backend
(preview subdomains of a `*.pages.dev` origin are allowed automatically).

### 8. Agent on your server (free-tier profile)
```bash
docker build -f agent.Dockerfile -t driftwatch-agent driftwatch/backend     # or build the binary from source
docker run -d --name driftwatch-agent --restart unless-stopped --user root \
  -v /var/run/docker.sock:/var/run/docker.sock:ro \
  -e DRIFTWATCH_URL=https://<service>.onrender.com \
  -e DRIFTWATCH_AGENT_KEY=dw_... \
  -e HEARTBEAT_INTERVAL=2m \
  driftwatch-agent
```
Add `-e DRIFTWATCH_COMPOSE_PROJECT=<name>` if the host runs several stacks. The agent polls Docker every
10 s and pushes immediately on change; `HEARTBEAT_INTERVAL=2m` only lowers idle traffic.

### 9. Optional: instant scans on `git push` (Cloudflare Worker)
```bash
cd driftwatch/webhook-worker && npm install
# FIRST edit wrangler.toml: BACKEND_URL = "https://<service>.onrender.com"
npx wrangler secret put GITHUB_WEBHOOK_SECRET     # same value you give GitHub
npx wrangler secret put DRIFTWATCH_SECRET         # must equal Render's WEBHOOK_SECRET
npx wrangler deploy
```
GitHub repo → Settings → Webhooks: Payload URL = worker URL, content type `application/json`, secret =
`GITHUB_WEBHOOK_SECRET`, event **push**.

### 10. Gemini (optional AI summaries)
Create a key at aistudio.google.com/apikey and set `GEMINI_API_KEY`. Defaults need no further config:
- `GEMINI_MODEL=gemini-4-hydrogen` — current free-tier flagship.
- `GEMINI_FALLBACK_MODEL=gemini-3.5-flash-lite` — Google's documented replacement for `gemini-2.5-flash`
  (retired Dec 1, 2026, now auto-routed); used automatically if the primary model errors or is unavailable.
  Other free-tier options: `gemini-3.8-flash`. Model names change often — just edit the env var, no code change.
- `GEMINI_API=interactions` (Google's recommended endpoint). If it ever misbehaves, set `generatecontent`.
Each distinct drift set is analyzed once (cached by SHA-256 fingerprint in Redis), so the free quota goes far.
Note: on Google's free tier, prompts may be used to improve its products; DriftWatch sends only redacted drift
data (service names, images, ports, non-secret env), but check Google's terms if that matters to you.

### 11. Email alerts (optional, Brevo free plan)
Emails go to the project owner's account email (the verified GitHub email) — never to arbitrary addresses.
They are sent through Brevo's HTTPS API, because Render's free tier blocks SMTP ports 25/465/587.
1. Create a free account at brevo.com (no card needed; 300 emails/day).
2. Add and verify a sender: **Senders, Domains & Dedicated IPs → Senders → Add a sender**, then click the confirmation
   link Brevo emails you. Menu names may differ slightly; what you need is a *verified sender address*.
3. Create an API key: **SMTP & API → API Keys → Generate a new API key**. Copy it once.
4. In Render → Environment add `BREVO_API_KEY` (the key), `EMAIL_FROM` (exactly the verified sender) and optionally
   `EMAIL_FROM_NAME`. Save; Render redeploys. Logs show `email alerts enabled (Brevo)`.
5. In the dashboard, open a project: the sidebar has an **Email alerts** switch and a **Send test email** button.
   New projects have it on by default. Click the test button and check your inbox (and spam).
What triggers an email: newly detected drifts at or above `EMAIL_MIN_SEVERITY` (default `warning`, so info-only
"extra container" drifts don't email), and an **agent offline** message once per outage (after `AGENT_STALE_AFTER`).
Budgets protect the free quota: at most `EMAIL_PROJECT_HOURLY_LIMIT` (6) per project per hour and
`EMAIL_DAILY_LIMIT` (200) overall; Discord alerts are unaffected.
`AGENT_STALE_AFTER` must be larger than the agents' `HEARTBEAT_INTERVAL` (5m vs 2m in the free-tier profile),
otherwise you will get false "agent offline" emails.
Deliverability: mail sent "from" a `@gmail.com` address through a third-party service often lands in spam. For reliable
inbox delivery use a sender on a domain you own and add Brevo's SPF/DKIM records.

### 12. Verify
Sign in → New project → run the agent → `GET /api/projects/:id` shows `agent_connected: true`. Then repeat
the drift experiments from [docs/LOCAL_DEVELOPMENT.md](LOCAL_DEVELOPMENT.md) (step A7) against production.

## Troubleshooting
| Symptom | Check |
|---|---|
| Agent `HTTP 401` | wrong/rotated key (`POST /api/projects/:id/rotate-agent-key`) |
| `agent_connected: false` | agent down or cannot reach `DRIFTWATCH_URL`; `AGENT_STALE_AFTER` shorter than `HEARTBEAT_INTERVAL` |
| Login redirects with `state_mismatch` | callback URL/`BACKEND_URL` mismatch, or cookies blocked |
| Browser CORS error | `ALLOWED_ORIGIN` must equal the Pages origin exactly (no trailing slash needed) |
| AI summary missing though `GEMINI_API_KEY` is set | server log (`gemini:` lines): wrong model name → set `GEMINI_MODEL`; or try `GEMINI_API=generatecontent` |
| No emails | server log: `email alerts disabled` (BREVO_API_KEY/EMAIL_FROM missing), `email alert failed` (Brevo message is logged: wrong key or unverified sender), or the daily/hourly limit message; try **Send test email** |
| False "agent offline" emails | `AGENT_STALE_AFTER` is not larger than the agent `HEARTBEAT_INTERVAL` |
| Dashboard calls `localhost:8080` in production | `VITE_API_BASE_URL` missing for that Pages environment; redeploy |
| Everything shows as "extra" | host runs other stacks: set `DRIFTWATCH_COMPOSE_PROJECT` |
| Expected env drift missing | the compose value uses `${VAR}` not defined in the repo's `.env` — skipped on purpose |
| Private repo "compose file not found" | sign in with GitHub (the OAuth token needs `repo`) or set a project `github_token` |
