# Local development and testing

Run the whole stack on your laptop (Linux/macOS, or WSL2 on Windows). Takes about 15 minutes.

## Prerequisites

**Install:** Go 1.22+, Node 20+, Docker Desktop (or Docker Engine), git. On Windows use WSL2 for the commands below.

### A1. Postgres + Redis (Docker)
```bash
docker run -d --name dw-pg -e POSTGRES_USER=dw -e POSTGRES_PASSWORD=dw -e POSTGRES_DB=driftwatch -p 5432:5432 postgres:16-alpine
docker run -d --name dw-redis -p 6379:6379 redis:7-alpine      # optional locally
```

### A2. GitHub OAuth App (the dashboard only signs in with GitHub)
GitHub → Settings → Developer settings → OAuth Apps → New:
- Homepage: `http://localhost:5173`
- Callback URL: `http://localhost:8080/api/auth/github/callback`
Copy the Client ID, generate a Client Secret.

### A3. Backend
```bash
cd driftwatch/backend
cp .env.example .env
```
Edit `.env`:
```
DATABASE_URL=postgres://dw:dw@localhost:5432/driftwatch?sslmode=disable
REDIS_URL=redis://localhost:6379
JWT_SECRET=<openssl rand -base64 48>
ENCRYPTION_KEY=<openssl rand -base64 48>
GITHUB_OAUTH_CLIENT_ID=...
GITHUB_OAUTH_CLIENT_SECRET=...
BACKEND_URL=http://localhost:8080
DASHBOARD_URL=http://localhost:5173
ALLOWED_ORIGIN=http://localhost:5173
SCAN_INTERVAL=15s
LOG_LEVEL=debug
```
```bash
go mod tidy                # first time only; creates go.sum
go run ./cmd/server
```
Expect "migration applied" for versions 1–8, then "HTTP server listening". Check: `curl localhost:8080/status` → `{"postgres":"ok","redis":"ok","status":"ok"}`.

### A4. Dashboard
```bash
cd driftwatch/dashboard
npm install            # .npmrc already sets legacy-peer-deps
npm run dev            # http://localhost:5173  (API defaults to http://localhost:8080)
```

### A5. A demo repo + stack
Create a **public** GitHub repo `dw-demo` with this `docker-compose.yml`:
```yaml
services:
  web:
    image: nginx:1.27-alpine
    restart: unless-stopped
    ports: ["8081:80"]
    environment:
      APP_ENV: production
  cache:
    image: redis:7-alpine
    restart: unless-stopped
```
Clone it and start it as compose project `demo`:
```bash
git clone https://github.com/<you>/dw-demo && cd dw-demo
docker compose -p demo up -d
```

### A6. Create the project and run the agent
1. Dashboard → Continue with GitHub → New project → pick `dw-demo` / `main`. **Copy the agent key (shown once).**
2. Run the agent as a container (works on Windows/macOS/Linux):
```bash
cd driftwatch/backend
docker build -f agent.Dockerfile -t driftwatch-agent .
docker run -d --name driftwatch-agent --user root \
  --add-host=host.docker.internal:host-gateway \
  -v /var/run/docker.sock:/var/run/docker.sock:ro \
  -e DRIFTWATCH_URL=http://host.docker.internal:8080 \
  -e DRIFTWATCH_AGENT_KEY=dw_... \
  -e DRIFTWATCH_COMPOSE_PROJECT=demo \
  driftwatch-agent
docker logs -f driftwatch-agent       # "pushed live state"
```
(Or on Linux/macOS/WSL: `DRIFTWATCH_URL=http://localhost:8080 DRIFTWATCH_AGENT_KEY=dw_... go run ./cmd/agent`.)
Within ~15 s the project should show no open drifts.

### A7. Cause drift on purpose
| Do this | You should see |
|---|---|
| `docker rm -f demo-cache-1` | `missing_container` (critical) |
| `docker compose -p demo up -d` | it auto-resolves |
| Edit `docker-compose.yml` in GitHub: `nginx:1.27-alpine` → `nginx:1.26-alpine` (don't redeploy) | `image_stale` after the next scan (≤ SCAN_INTERVAL) |
| Change `APP_ENV: production` → `staging` in GitHub | `env_mismatch` for `APP_ENV` |
| `docker run -d --name stray --label com.docker.compose.project=demo --label com.docker.compose.service=stray nginx:alpine` | `extra_container` (info) |
Note: `docker stop` of a service **without** `restart: always/unless-stopped` that exits 0 is treated as a finished job, not drift — that's why the demo compose sets `restart: unless-stopped`.

Debug scan logic any time: `POST /api/projects/:id/scan` (forces a rescan) and read the server log at `LOG_LEVEL=debug`.

### A8. API-only smoke test (no OAuth, no dashboard)
```bash
curl -s -XPOST localhost:8080/api/auth/register -H 'content-type: application/json' -d '{"email":"me@x.co","password":"longenough1"}'
TOKEN=$(curl -s -XPOST localhost:8080/api/auth/login -H 'content-type: application/json' -d '{"email":"me@x.co","password":"longenough1"}' | jq -r .data.token)
curl -s -XPOST localhost:8080/api/projects -H "authorization: Bearer $TOKEN" -H 'content-type: application/json' \
  -d '{"name":"demo","repo_owner":"<you>","repo_name":"dw-demo"}'     # returns agent_key
curl -s localhost:8080/api/projects/<id>/drifts?status=open -H "authorization: Bearer $TOKEN"
```

### A9. Unit tests
`cd driftwatch/backend && go test -race -count=1 ./...`
