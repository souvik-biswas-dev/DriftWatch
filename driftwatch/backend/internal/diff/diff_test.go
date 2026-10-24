package diff

import (
	"strings"
	"testing"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

func cs(name, image string, running bool, env map[string]string, ports ...string) model.ContainerState {
	if env == nil {
		env = map[string]string{}
	}
	return model.ContainerState{Name: name, Image: image, Running: running, Env: env, Ports: ports}
}

func find(ds []model.Drift, typ, container string) *model.Drift {
	for i := range ds {
		if ds[i].Type == typ && ds[i].Container == container {
			return &ds[i]
		}
	}
	return nil
}

func TestNoDrift(t *testing.T) {
	live := []model.ContainerState{cs("web", "nginx:1.25", true, map[string]string{"A": "1", "PATH": "/bin"}, "8080:80/tcp")}
	decl := []model.ContainerState{cs("web", "docker.io/library/nginx:1.25", true, map[string]string{"A": "1"}, "8080:80/tcp")}
	if got := Compute(live, decl); len(got) != 0 {
		t.Fatalf("expected no drift, got %+v", got)
	}
}

func TestMissingExtraImageEnvPort(t *testing.T) {
	live := []model.ContainerState{
		cs("api", "api:1.0", true, map[string]string{"LOG_LEVEL": "debug", "DB_PASSWORD": "hunter2"}, "3000:3000/tcp"),
		cs("stray", "busybox", true, nil),
	}
	decl := []model.ContainerState{
		cs("api", "api:2.0", true, map[string]string{"LOG_LEVEL": "info", "DB_PASSWORD": "different", "NEW": "x"}, "3001:3000/tcp"),
		cs("cache", "redis:7", true, nil),
	}
	got := Compute(live, decl)

	if d := find(got, model.TypeMissing, "cache"); d == nil || d.Severity != model.SevCritical || d.Declared != "redis:7" {
		t.Errorf("missing cache: %+v", d)
	}
	if d := find(got, model.TypeExtra, "stray"); d == nil || d.Severity != model.SevInfo {
		t.Errorf("extra stray: %+v", d)
	}
	if d := find(got, model.TypeImageStale, "api"); d == nil || d.Live != "api:1.0" || d.Declared != "api:2.0" {
		t.Errorf("image: %+v", d)
	}
	if d := find(got, model.TypePortChanged, "api"); d == nil || d.Live != "3000:3000/tcp" || d.Declared != "3001:3000/tcp" {
		t.Errorf("port: %+v", d)
	}

	envs := map[string]model.Drift{}
	for _, d := range got {
		if d.Type == model.TypeEnvMismatch {
			envs[d.Subject] = d
		}
	}
	if len(envs) != 3 {
		t.Fatalf("expected 3 env drifts (one per key), got %d: %+v", len(envs), envs)
	}
	if envs["LOG_LEVEL"].Live != "LOG_LEVEL=debug" || envs["LOG_LEVEL"].Severity != model.SevWarning {
		t.Errorf("LOG_LEVEL: %+v", envs["LOG_LEVEL"])
	}
	if envs["NEW"].Live != "NEW=<unset>" {
		t.Errorf("NEW should be unset live: %+v", envs["NEW"])
	}
	pw := envs["DB_PASSWORD"]
	if pw.Severity != model.SevCritical || strings.Contains(pw.Live+pw.Declared, "hunter2") || strings.Contains(pw.Declared, "different") {
		t.Errorf("secret values must be redacted: %+v", pw)
	}
}

func TestStoppedContainerIsMissingUnlessFinishedOneShot(t *testing.T) {
	zero, one := 0, 1
	decl := []model.ContainerState{
		{Name: "migrate", Image: "m", Env: map[string]string{}, Running: true},
		{Name: "web", Image: "w", Env: map[string]string{}, Running: true, Restart: "unless-stopped"},
		{Name: "crash", Image: "c", Env: map[string]string{}, Running: true},
	}
	live := []model.ContainerState{
		{Name: "migrate", Image: "m", Running: false, Status: "exited", ExitCode: &zero},
		{Name: "web", Image: "w", Running: false, Status: "exited", ExitCode: &zero},
		{Name: "crash", Image: "c", Running: false, Status: "exited", ExitCode: &one},
	}
	got := Compute(live, decl)
	if find(got, model.TypeMissing, "migrate") != nil {
		t.Error("finished one-shot job must not be drift")
	}
	if d := find(got, model.TypeMissing, "web"); d == nil || d.Live != "exited" {
		t.Errorf("always-restart service that exited must be missing: %+v", d)
	}
	if find(got, model.TypeMissing, "crash") == nil {
		t.Error("non-zero exit must be missing")
	}
}

func TestStoppedExtraContainerIgnored(t *testing.T) {
	live := []model.ContainerState{{Name: "old", Image: "x", Running: false}}
	if got := Compute(live, nil); len(got) != 0 {
		t.Fatalf("exited leftovers are not drift: %+v", got)
	}
}

func TestUnresolvedAreSkipped(t *testing.T) {
	live := []model.ContainerState{cs("db", "postgres:16", true, map[string]string{"TZ": "UTC"})}
	decl := []model.ContainerState{{
		Name: "db", Image: "", Running: true, Env: map[string]string{},
		Unresolved: []string{"image", "env:TZ"},
	}}
	if got := Compute(live, decl); len(got) != 0 {
		t.Fatalf("unresolved image/env must not drift: %+v", got)
	}
}

func TestContainerNameAlias(t *testing.T) {
	live := []model.ContainerState{{Name: "my-web", Image: "nginx", Running: true, Env: map[string]string{}}}
	decl := []model.ContainerState{{Name: "web", ContainerName: "my-web", Image: "nginx", Running: true, Env: map[string]string{}}}
	if got := Compute(live, decl); len(got) != 0 {
		t.Fatalf("container_name should map live container to its service: %+v", got)
	}
}

func TestOutputIsStable(t *testing.T) {
	live := []model.ContainerState{cs("b", "x:1", true, nil), cs("a", "x:1", true, nil)}
	decl := []model.ContainerState{cs("b", "x:2", true, nil), cs("a", "x:2", true, nil)}
	got := Compute(live, decl)
	if len(got) != 2 || got[0].Container != "a" || got[1].Container != "b" {
		t.Fatalf("not alphabetical: %+v", got)
	}
}

func TestNormalizeImage(t *testing.T) {
	eq := [][2]string{
		{"nginx", "nginx:latest"},
		{"nginx", "docker.io/library/nginx:latest"},
		{"library/nginx:1", "nginx:1"},
		{"Registry:5000/Img:1", "registry:5000/img:1"},
	}
	for _, p := range eq {
		if NormalizeImage(p[0]) != NormalizeImage(p[1]) {
			t.Errorf("%q should equal %q (%q vs %q)", p[0], p[1], NormalizeImage(p[0]), NormalizeImage(p[1]))
		}
	}
	ne := [][2]string{
		{"nginx:1.25", "nginx:1.26"},
		{"ghcr.io/a/app:1", "docker.io/a/app:1"},
		{"app:1", "app:1@sha256:abc"},
	}
	for _, p := range ne {
		if NormalizeImage(p[0]) == NormalizeImage(p[1]) {
			t.Errorf("%q should differ from %q", p[0], p[1])
		}
	}
	if got := NormalizeImage("registry:5000/img"); got != "registry:5000/img:latest" {
		t.Errorf("registry port mistaken for tag: %q", got)
	}
}

func TestSeverityForEnvKey(t *testing.T) {
	crit := []string{"DB_PASSWORD", "db_password", "API_SECRET", "API_KEY", "GITHUB_TOKEN", "DATABASE_URL", "DB_HOST"}
	warn := []string{"APP_ENV", "LOG_LEVEL", "DEBUG"}
	for _, k := range crit {
		if SeverityForEnvKey(k) != model.SevCritical {
			t.Errorf("%s should be critical", k)
		}
	}
	for _, k := range warn {
		if SeverityForEnvKey(k) != model.SevWarning {
			t.Errorf("%s should be warning", k)
		}
	}
}

func TestRedact(t *testing.T) {
	if Redact("APP_ENV", "prod") != "prod" {
		t.Error("non-secret must pass through")
	}
	for _, k := range []string{"DB_PASSWORD", "STRIPE_SECRET_KEY", "AUTH_HEADER"} {
		if Redact(k, "v") != "<redacted>" {
			t.Errorf("%s should be redacted", k)
		}
	}
	if Redact("DB_HOST", "postgres://u:pw@host/db") != "<redacted>" {
		t.Error("credentials embedded in a URL must be redacted regardless of key")
	}
	in := []model.ContainerState{{Name: "a", Env: map[string]string{"TOKEN": "x", "OK": "y"}}}
	out := RedactStates(in)
	if out[0].Env["TOKEN"] != "<redacted>" || out[0].Env["OK"] != "y" || in[0].Env["TOKEN"] != "x" {
		t.Errorf("RedactStates must copy, not mutate: in=%v out=%v", in[0].Env, out[0].Env)
	}
}
