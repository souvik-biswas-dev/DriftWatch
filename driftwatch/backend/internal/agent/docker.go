// Package agent is the DriftWatch agent: it runs next to a Docker daemon, reads
// the live container state and pushes it to the backend over HTTPS. The backend
// never connects in, so this works behind NAT and firewalls.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
	"github.com/souvik-biswas-dev/driftwatch/internal/ports"
)

const (
	labelService = "com.docker.compose.service"
	labelProject = "com.docker.compose.project"
	// LabelIgnore excludes a container from monitoring (the agent image sets it).
	LabelIgnore = "driftwatch.ignore"
)

// Docker is a minimal Docker Engine API client (read-only: list + inspect).
type Docker struct {
	hc   *http.Client
	base string
}

// NewDocker connects to a DOCKER_HOST value: unix:///path, tcp://host:port,
// http(s)://host:port. Empty means the default unix socket.
func NewDocker(host string) (*Docker, error) {
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	switch {
	case strings.HasPrefix(host, "unix://"):
		sock := strings.TrimPrefix(host, "unix://")
		tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", sock)
		}}
		return &Docker{hc: &http.Client{Transport: tr, Timeout: 30 * time.Second}, base: "http://docker"}, nil
	case strings.HasPrefix(host, "tcp://"):
		return &Docker{hc: &http.Client{Timeout: 30 * time.Second}, base: "http://" + strings.TrimPrefix(host, "tcp://")}, nil
	case strings.HasPrefix(host, "http://"), strings.HasPrefix(host, "https://"):
		u, err := url.Parse(host)
		if err != nil {
			return nil, err
		}
		return &Docker{hc: &http.Client{Timeout: 30 * time.Second}, base: strings.TrimRight(u.String(), "/")}, nil
	}
	return nil, fmt.Errorf("unsupported DOCKER_HOST %q", host)
}

func (d *Docker) get(ctx context.Context, path string, out any) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, d.base+path, nil)
	resp, err := d.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("docker GET %s: %d %s", path, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type listItem struct {
	ID string `json:"Id"`
}

type portBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

type inspect struct {
	ID    string `json:"Id"`
	Name  string `json:"Name"`
	State struct {
		Status   string `json:"Status"`
		Running  bool   `json:"Running"`
		ExitCode int    `json:"ExitCode"`
	} `json:"State"`
	Config struct {
		Image  string            `json:"Image"`
		Env    []string          `json:"Env"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		PortBindings map[string][]portBinding `json:"PortBindings"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Ports map[string][]portBinding `json:"Ports"`
	} `json:"NetworkSettings"`
}

// Options tune what Collect reports.
type Options struct {
	// ComposeProject, when set, restricts monitoring to containers of that
	// docker compose project (label com.docker.compose.project). Recommended on
	// hosts that run several stacks, otherwise every other container is "extra".
	ComposeProject string
	// SelfID is this agent's own container id/hostname prefix (excluded).
	SelfID string
}

// Collect reads every container and returns the live snapshot.
func (d *Docker) Collect(ctx context.Context, opt Options) (model.LiveSnapshot, error) {
	var list []listItem
	if err := d.get(ctx, "/containers/json?all=1", &list); err != nil {
		return model.LiveSnapshot{}, err
	}

	infos := make([]*inspect, len(list))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, it := range list {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, id string) {
			defer wg.Done()
			defer func() { <-sem }()
			var in inspect
			// A container that vanishes between list and inspect is skipped.
			if err := d.get(ctx, "/containers/"+id+"/json", &in); err == nil {
				infos[i] = &in
			}
		}(i, it.ID)
	}
	wg.Wait()

	return BuildSnapshot(infos, opt), nil
}

// BuildSnapshot turns inspect results into a snapshot (pure; unit-tested).
func BuildSnapshot(infos []*inspect, opt Options) model.LiveSnapshot {
	byService := map[string]model.ContainerState{}
	for _, in := range infos {
		if in == nil || skip(in, opt) {
			continue
		}
		cs := toState(in)
		if prev, dup := byService[cs.Name]; dup && prev.Running && !cs.Running {
			continue // scaled service: prefer a running replica
		}
		byService[cs.Name] = cs
	}
	names := make([]string, 0, len(byService))
	for n := range byService {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]model.ContainerState, 0, len(names))
	for _, n := range names {
		out = append(out, byService[n])
	}
	host, _ := os.Hostname()
	return model.LiveSnapshot{Containers: out, CapturedAt: time.Now().UTC().Format(time.RFC3339), Host: host}
}

func skip(in *inspect, opt Options) bool {
	if strings.EqualFold(in.Config.Labels[LabelIgnore], "true") {
		return true
	}
	if opt.SelfID != "" && len(opt.SelfID) >= 6 && strings.HasPrefix(in.ID, opt.SelfID) {
		return true
	}
	if opt.ComposeProject != "" && in.Config.Labels[labelProject] != opt.ComposeProject {
		return true
	}
	return false
}

func toState(in *inspect) model.ContainerState {
	cname := strings.TrimPrefix(in.Name, "/")
	// Compose names containers "<project>-<service>-<n>"; the service name is
	// what docker-compose.yml declares, so that is what we report.
	name := in.Config.Labels[labelService]
	if name == "" {
		name = cname
	}

	env := make(map[string]string, len(in.Config.Env))
	for _, kv := range in.Config.Env {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}

	// Running containers expose live bindings; stopped ones only the configured ones.
	bindings := in.NetworkSettings.Ports
	if !in.State.Running || len(bindings) == 0 {
		bindings = in.HostConfig.PortBindings
	}
	var specs []string
	for key, bs := range bindings { // key: "80/tcp"
		cport, proto, _ := strings.Cut(key, "/")
		for _, b := range bs {
			if b.HostPort != "" {
				specs = append(specs, b.HostPort+":"+cport+"/"+proto)
			}
		}
	}

	cs := model.ContainerState{
		Name: name, Image: in.Config.Image, Env: env, Ports: ports.Normalize(specs),
		Running: in.State.Running, Status: in.State.Status, ContainerName: cname,
	}
	if !in.State.Running {
		code := in.State.ExitCode
		cs.ExitCode = &code
	}
	return cs
}
