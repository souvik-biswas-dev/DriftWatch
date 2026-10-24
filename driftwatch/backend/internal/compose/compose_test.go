package compose

import (
	"reflect"
	"testing"
)

func TestInterpolate(t *testing.T) {
	vars := map[string]string{"TAG": "1.25", "EMPTY": "", "NAME": "db"}
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"nginx:${TAG}", "nginx:1.25", true},
		{"nginx:$TAG", "nginx:1.25", true},
		{"cost: $$5", "cost: $5", true},
		{"${EMPTY:-fallback}", "fallback", true},
		{"${EMPTY-fallback}", "", true},
		{"${NAME:+yes}", "yes", true},
		{"${EMPTY:+yes}", "", true},
		{"${NAME:?need it}", "db", true},
		{"${EMPTY:?need it}", "", false},
		{"nginx:${UNKNOWN}", "nginx:", false},
		{"nginx:${UNKNOWN:-latest}", "", false}, // unknown even with a default: unresolved
		{"plain", "plain", true},
		{"trailing $", "trailing $", true},
	}
	for _, c := range cases {
		got, ok := Interpolate(c.in, vars)
		if ok != c.ok {
			t.Errorf("Interpolate(%q) ok=%v want %v", c.in, ok, c.ok)
		}
		if c.ok && got != c.want {
			t.Errorf("Interpolate(%q) = %q want %q", c.in, got, c.want)
		}
	}
}

const sample = `
x-common: &common
  restart: unless-stopped
  environment:
    LOG_LEVEL: info

services:
  web:
    <<: *common
    image: nginx:1.25
    container_name: my-web
    ports:
      - "8080:80"
      - 127.0.0.1:8443:443
      - target: 9000
        published: 9001
        protocol: udp
    environment:
      APP_ENV: production
      DEBUG: true
      VERSION: 1.0
      INHERITED:
      DB_URL: ${DATABASE_URL}
  db:
    image: postgres:${PG_TAG}
    environment:
      - POSTGRES_USER=app
      - POSTGRES_PASSWORD=s3cret=with=equals
      - TZ
  worker:
    image: busybox
    profiles: ["jobs"]
  zero:
    image: busybox
    deploy:
      replicas: 0
  built:
    build: .
`

func TestParseCompose(t *testing.T) {
	got, err := Parse([]byte(sample), map[string]string{"PG_TAG": "16"})
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	byName := map[string]int{}
	for i, c := range got {
		names = append(names, c.Name)
		byName[c.Name] = i
	}
	if want := []string{"built", "db", "web"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("services = %v, want %v (profiles/replicas:0 must be skipped)", names, want)
	}

	web := got[byName["web"]]
	if web.Image != "nginx:1.25" || web.ContainerName != "my-web" {
		t.Errorf("web image/container_name: %+v", web)
	}
	wantPorts := []string{"8080:80/tcp", "8443:443/tcp", "9001:9000/udp"}
	if !reflect.DeepEqual(web.Ports, wantPorts) {
		t.Errorf("web ports = %v want %v", web.Ports, wantPorts)
	}
	if web.Env["APP_ENV"] != "production" || web.Env["DEBUG"] != "true" || web.Env["VERSION"] != "1.0" {
		t.Errorf("web env raw scalars wrong: %v", web.Env)
	}
	if web.Restart != "unless-stopped" {
		t.Errorf("merge key not applied, restart = %q", web.Restart)
	}
	if !reflect.DeepEqual(web.Unresolved, []string{"env:DB_URL", "env:INHERITED"}) {
		t.Errorf("web unresolved = %v", web.Unresolved)
	}

	db := got[byName["db"]]
	if db.Image != "postgres:16" {
		t.Errorf("db image = %q", db.Image)
	}
	if db.Env["POSTGRES_PASSWORD"] != "s3cret=with=equals" {
		t.Errorf("env value with '=' mangled: %q", db.Env["POSTGRES_PASSWORD"])
	}
	if !reflect.DeepEqual(db.Unresolved, []string{"env:TZ"}) {
		t.Errorf("db unresolved = %v", db.Unresolved)
	}

	built := got[byName["built"]]
	if built.Image != "" {
		t.Errorf("build-only service should have empty image, got %q", built.Image)
	}
}

func TestParseUnresolvedImage(t *testing.T) {
	got, err := Parse([]byte("services:\n  a:\n    image: foo:${TAG:-latest}\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Image != "" || !reflect.DeepEqual(got[0].Unresolved, []string{"image"}) {
		t.Fatalf("unknown variable must mark image unresolved: %+v", got[0])
	}
}

func TestParseEmptyAndInvalid(t *testing.T) {
	if got, err := Parse([]byte(""), nil); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	if _, err := Parse([]byte("services: [unclosed"), nil); err == nil {
		t.Fatal("expected a YAML error")
	}
}

func TestParseDotEnv(t *testing.T) {
	got := ParseDotEnv([]byte("# c\nA=1\nexport B=\"two words\"\nC='x' \nD=val # trailing\n\nbad line\n"))
	want := map[string]string{"A": "1", "B": "two words", "C": "x", "D": "val"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}
