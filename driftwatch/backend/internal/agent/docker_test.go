package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func mk(id, name, image string, running bool, labels map[string]string, env []string, netPorts map[string][]portBinding) *inspect {
	in := &inspect{ID: id, Name: "/" + name}
	in.State.Running = running
	in.State.Status = map[bool]string{true: "running", false: "exited"}[running]
	in.Config.Image, in.Config.Env, in.Config.Labels = image, env, labels
	in.NetworkSettings.Ports = netPorts
	return in
}

func TestBuildSnapshotUsesComposeServiceName(t *testing.T) {
	web := mk("aaa111bbb222", "shop-web-1", "nginx:1.25", true,
		map[string]string{labelService: "web", labelProject: "shop"},
		[]string{"APP_ENV=prod", "TOKEN=a=b"},
		map[string][]portBinding{
			"80/tcp":  {{HostIP: "0.0.0.0", HostPort: "8080"}, {HostIP: "::", HostPort: "8080"}},
			"443/tcp": nil, // exposed but unpublished
		})
	snap := BuildSnapshot([]*inspect{web}, Options{})
	if len(snap.Containers) != 1 {
		t.Fatalf("got %+v", snap.Containers)
	}
	c := snap.Containers[0]
	if c.Name != "web" || c.ContainerName != "shop-web-1" {
		t.Errorf("must report the compose SERVICE name, got name=%q container=%q", c.Name, c.ContainerName)
	}
	if !reflect.DeepEqual(c.Ports, []string{"8080:80/tcp"}) {
		t.Errorf("ports = %v (dual-stack bindings must dedupe, unpublished must be dropped)", c.Ports)
	}
	if c.Env["TOKEN"] != "a=b" || c.Env["APP_ENV"] != "prod" {
		t.Errorf("env = %v", c.Env)
	}
}

func TestFilteringAndReplicas(t *testing.T) {
	self := mk("self0000000000", "driftwatch-agent", "dw", true, nil, nil, nil)
	ignored := mk("ign000000000", "x", "x", true, map[string]string{LabelIgnore: "true"}, nil, nil)
	other := mk("oth000000000", "o-db-1", "pg", true, map[string]string{labelService: "db", labelProject: "other"}, nil, nil)
	mine := mk("min000000000", "p-db-1", "pg", true, map[string]string{labelService: "db", labelProject: "p"}, nil, nil)
	stoppedReplica := mk("rep000000000", "p-db-2", "pg", false, map[string]string{labelService: "db", labelProject: "p"}, nil, nil)

	snap := BuildSnapshot([]*inspect{self, ignored, other, mine, stoppedReplica, nil},
		Options{ComposeProject: "p", SelfID: "self0000"})
	if len(snap.Containers) != 1 || snap.Containers[0].ContainerName != "p-db-1" || !snap.Containers[0].Running {
		t.Fatalf("got %+v", snap.Containers)
	}

	all := BuildSnapshot([]*inspect{self, ignored, other}, Options{SelfID: "self0000"})
	if len(all.Containers) != 1 || all.Containers[0].ContainerName != "o-db-1" {
		t.Fatalf("self and ignore-labelled containers must be excluded: %+v", all.Containers)
	}
}

func TestStoppedContainerReportsExitCodeAndConfiguredPorts(t *testing.T) {
	in := mk("id0000000000", "job", "busybox", false, nil, nil, nil)
	in.State.ExitCode = 0
	in.HostConfig.PortBindings = map[string][]portBinding{"9000/udp": {{HostPort: "9001"}}}
	c := BuildSnapshot([]*inspect{in}, Options{}).Containers[0]
	if c.Running || c.ExitCode == nil || *c.ExitCode != 0 || c.Status != "exited" {
		t.Errorf("state: %+v", c)
	}
	if !reflect.DeepEqual(c.Ports, []string{"9001:9000/udp"}) {
		t.Errorf("ports: %v", c.Ports)
	}
}

// A fake Docker Engine API over HTTP exercises Collect end to end.
func TestCollectAgainstFakeDocker(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/containers/json", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("all") != "1" {
			t.Error("must list ALL containers, including stopped ones")
		}
		_ = json.NewEncoder(w).Encode([]map[string]string{{"Id": "c1"}, {"Id": "gone"}})
	})
	mux.HandleFunc("/containers/c1/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Id":"c1xxxxxxxxxx","Name":"/p-api-1","State":{"Status":"running","Running":true},
			"Config":{"Image":"api:1","Env":["A=1"],"Labels":{"com.docker.compose.service":"api"}},
			"HostConfig":{"PortBindings":{}},"NetworkSettings":{"Ports":{"3000/tcp":[{"HostIp":"0.0.0.0","HostPort":"3000"}]}}}`))
	})
	mux.HandleFunc("/containers/gone/json", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	d, err := NewDocker(strings.Replace(srv.URL, "http://", "tcp://", 1))
	if err != nil {
		t.Fatal(err)
	}
	snap, err := d.Collect(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Containers) != 1 || snap.Containers[0].Name != "api" ||
		!reflect.DeepEqual(snap.Containers[0].Ports, []string{"3000:3000/tcp"}) {
		t.Fatalf("%+v", snap.Containers)
	}
}

func TestNewDockerRejectsUnknownScheme(t *testing.T) {
	if _, err := NewDocker("ftp://x"); err == nil {
		t.Fatal("expected error")
	}
}
