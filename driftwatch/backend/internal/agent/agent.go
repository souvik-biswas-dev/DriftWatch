package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

// Version is reported to the backend.
const Version = "2.0.0"

// Config is the agent's configuration.
type Config struct {
	BackendURL string
	AgentKey   string
	DockerHost string
	Options    Options
	// PollEvery: how often Docker is read. A change is pushed immediately.
	PollEvery time.Duration
	// Heartbeat: unchanged state is still pushed this often, so the backend
	// knows the agent is alive.
	Heartbeat time.Duration
}

// Run polls Docker and pushes state until ctx is cancelled.
func Run(ctx context.Context, cfg Config) error {
	docker, err := NewDocker(cfg.DockerHost)
	if err != nil {
		return err
	}
	pusher := &pusher{
		endpoint: strings.TrimRight(cfg.BackendURL, "/") + "/api/agent/state",
		key:      cfg.AgentKey,
		hc:       &http.Client{Timeout: 20 * time.Second},
	}
	slog.Info("driftwatch agent started", "version", Version, "backend", cfg.BackendURL,
		"poll", cfg.PollEvery.String(), "heartbeat", cfg.Heartbeat.String(), "compose_project", cfg.Options.ComposeProject)

	var lastHash string
	var lastPush, retryAt time.Time
	backoff := time.Second

	tick := func() {
		if time.Now().Before(retryAt) {
			return // backing off after a failed push
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		snap, err := docker.Collect(cctx, cfg.Options)
		cancel()
		if err != nil {
			slog.Error("read docker state", "error", err)
			return
		}
		snap.AgentVersion = Version

		h := hashState(snap.Containers)
		if h == lastHash && time.Since(lastPush) < cfg.Heartbeat {
			return // nothing changed and the backend has heard from us recently
		}
		if err := pusher.push(ctx, snap); err != nil {
			slog.Error("push state", "error", err, "retry_in", backoff.String())
			retryAt = time.Now().Add(backoff)
			backoff = min(backoff*2, 30*time.Second)
			return
		}
		backoff, retryAt = time.Second, time.Time{}
		lastHash, lastPush = h, time.Now()
		slog.Info("pushed live state", "containers", len(snap.Containers))
	}

	tick()
	t := time.NewTicker(cfg.PollEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			tick()
		}
	}
}

// hashState hashes the container list only (not captured_at), so a push
// happens exactly when something changed.
func hashState(cs []model.ContainerState) string {
	b, _ := json.Marshal(cs)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type pusher struct {
	endpoint, key string
	hc            *http.Client
}

func (p *pusher) push(ctx context.Context, snap model.LiveSnapshot) error {
	body, _ := json.Marshal(snap)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-DriftWatch-Agent-Key", p.key)
	resp, err := p.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		hint := ""
		if resp.StatusCode == http.StatusUnauthorized {
			hint = " (check DRIFTWATCH_AGENT_KEY)"
		}
		return fmt.Errorf("backend rejected push: HTTP %d %s%s", resp.StatusCode, strings.TrimSpace(string(b)), hint)
	}
	return nil
}
