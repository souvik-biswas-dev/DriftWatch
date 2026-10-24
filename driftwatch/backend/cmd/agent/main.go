// Command agent runs on the machine that has Docker and pushes live container
// state to the DriftWatch backend.
//
//	DRIFTWATCH_URL              required  backend base URL
//	DRIFTWATCH_AGENT_KEY        required  key shown once when the project was created
//	DOCKER_HOST                 optional  default unix:///var/run/docker.sock
//	DRIFTWATCH_COMPOSE_PROJECT  optional  only watch this docker compose project
//	POLL_INTERVAL               optional  how often Docker is read (default 10s)
//	HEARTBEAT_INTERVAL          optional  max time between pushes (default 45s)
//	LOG_LEVEL                   optional  debug|info|warn|error
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/souvik-biswas-dev/driftwatch/internal/agent"
	"github.com/souvik-biswas-dev/driftwatch/internal/logx"
)

func main() {
	logx.Setup(os.Getenv("LOG_LEVEL"))
	if err := run(); err != nil {
		slog.Error("agent fatal", "error", err)
		os.Exit(1)
	}
}

func run() error {
	url := strings.TrimSpace(os.Getenv("DRIFTWATCH_URL"))
	key := strings.TrimSpace(os.Getenv("DRIFTWATCH_AGENT_KEY"))
	if url == "" {
		return fmt.Errorf("DRIFTWATCH_URL is required")
	}
	if key == "" {
		return fmt.Errorf("DRIFTWATCH_AGENT_KEY is required")
	}
	self, _ := os.Hostname() // in a container, the hostname is the short container id

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return agent.Run(ctx, agent.Config{
		BackendURL: url,
		AgentKey:   key,
		DockerHost: os.Getenv("DOCKER_HOST"),
		Options:    agent.Options{ComposeProject: os.Getenv("DRIFTWATCH_COMPOSE_PROJECT"), SelfID: self},
		PollEvery:  duration("POLL_INTERVAL", 10*time.Second, 2*time.Second),
		Heartbeat:  duration("HEARTBEAT_INTERVAL", 45*time.Second, 10*time.Second),
	})
}

func duration(env string, def, floor time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(env))
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		if n, e := strconv.Atoi(v); e == nil {
			d = time.Duration(n) * time.Second
		} else {
			return def
		}
	}
	if d < floor {
		return floor
	}
	return d
}
