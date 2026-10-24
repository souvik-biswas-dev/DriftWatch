// Package diff is the drift engine: a deterministic comparison of live Docker
// state against the state declared in docker-compose.yml.
package diff

import (
	"regexp"
	"sort"
	"strings"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
)

// Compute returns every drift between live and declared, in stable order
// (services alphabetical; within a service: image, env keys sorted, ports).
//
// Rules:
//   - declared service with no running container        -> missing_container (critical)
//     (a container that exited 0 and is not meant to restart is a finished
//     one-shot job, not drift)
//   - running container with no declared service         -> extra_container   (info)
//   - image reference differs (registry/repo/tag/digest) -> image_stale       (warning)
//   - a declared env var is unset or different           -> env_mismatch      (critical for
//     secrets/DB keys, else warning)
//   - a declared published port is not bound             -> port_changed      (warning)
//
// Image/env/port checks only run for running containers, and skip anything the
// compose parser marked Unresolved (it depends on variables we cannot see).
func Compute(live, declared []model.ContainerState) []model.Drift {
	decl := map[string]model.ContainerState{}
	for _, d := range declared {
		decl[d.Name] = d
	}
	byContainerName := map[string]string{} // container_name: -> service
	for _, d := range declared {
		if d.ContainerName != "" {
			byContainerName[d.ContainerName] = d.Name
		}
	}

	liveIdx := map[string]model.ContainerState{}
	for _, l := range live {
		name := l.Name
		if _, ok := decl[name]; !ok {
			// Non-compose container that matches a declared container_name.
			if svc, ok := byContainerName[l.Name]; ok {
				name = svc
			} else if svc, ok := byContainerName[l.ContainerName]; ok && l.ContainerName != "" {
				name = svc
			}
		}
		if prev, dup := liveIdx[name]; dup && prev.Running && !l.Running {
			continue // prefer a running replica
		}
		l.Name = name
		liveIdx[name] = l
	}

	nameSet := map[string]struct{}{}
	for n := range decl {
		nameSet[n] = struct{}{}
	}
	for n := range liveIdx {
		nameSet[n] = struct{}{}
	}
	names := make([]string, 0, len(nameSet))
	for n := range nameSet {
		names = append(names, n)
	}
	sort.Strings(names)

	var out []model.Drift
	for _, name := range names {
		d, hasD := decl[name]
		l, hasL := liveIdx[name]

		switch {
		case hasD && !hasL:
			out = append(out, missing(name, d, "not running"))
			continue
		case hasD && hasL && !l.Running:
			if finishedOneShot(d, l) {
				continue
			}
			state := l.Status
			if state == "" {
				state = "not running"
			}
			out = append(out, missing(name, d, state))
			continue
		case hasL && !hasD:
			if l.Running {
				out = append(out, model.Drift{
					Type: model.TypeExtra, Container: name,
					Live: l.Image, Severity: model.SevInfo,
				})
			}
			continue
		}

		// Both sides present and the container is running.
		if d.Image != "" && l.Image != "" && !has(d.Unresolved, "image") &&
			!strings.HasPrefix(l.Image, "sha256:") &&
			NormalizeImage(d.Image) != NormalizeImage(l.Image) {
			out = append(out, model.Drift{
				Type: model.TypeImageStale, Container: name,
				Live: l.Image, Declared: d.Image, Severity: model.SevWarning,
			})
		}

		keys := make([]string, 0, len(d.Env))
		for k := range d.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			want := d.Env[k]
			got, set := l.Env[k]
			if set && got == want {
				continue
			}
			liveStr := "<unset>"
			if set {
				liveStr = Redact(k, got)
			}
			out = append(out, model.Drift{
				Type: model.TypeEnvMismatch, Container: name, Subject: k,
				Live: k + "=" + liveStr, Declared: k + "=" + Redact(k, want),
				Severity: SeverityForEnvKey(k),
			})
		}

		liveSet := map[string]bool{}
		for _, p := range l.Ports {
			liveSet[p] = true
		}
		for _, p := range d.Ports {
			if !liveSet[p] {
				out = append(out, model.Drift{
					Type: model.TypePortChanged, Container: name,
					Live: join(l.Ports), Declared: join(d.Ports), Severity: model.SevWarning,
				})
				break
			}
		}
	}
	return out
}

func missing(name string, d model.ContainerState, liveState string) model.Drift {
	decl := d.Image
	if decl == "" {
		decl = "(built from source)"
	}
	return model.Drift{
		Type: model.TypeMissing, Container: name,
		Live: liveState, Declared: decl, Severity: model.SevCritical,
	}
}

// finishedOneShot reports whether a stopped container is a job that ran to
// completion (exit 0) and is not supposed to be restarted.
func finishedOneShot(d, l model.ContainerState) bool {
	if l.ExitCode == nil || *l.ExitCode != 0 {
		return false
	}
	r := strings.ToLower(d.Restart)
	return r != "always" && r != "unless-stopped"
}

func join(p []string) string {
	cp := append([]string(nil), p...)
	sort.Strings(cp)
	return strings.Join(cp, ",")
}

func has(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// NormalizeImage canonicalizes an image reference so equivalent spellings
// compare equal: docker.io/library/nginx == nginx == nginx:latest.
// The tag is the part after the last ":" that follows the last "/", so
// registry ports ("registry:5000/img:1") are handled correctly.
func NormalizeImage(ref string) string {
	ref = strings.TrimSpace(ref)
	digest := ""
	if i := strings.Index(ref, "@"); i >= 0 {
		ref, digest = ref[:i], ref[i:]
	}
	for _, p := range []string{"index.docker.io/", "registry-1.docker.io/", "docker.io/"} {
		ref = strings.TrimPrefix(ref, p)
	}
	ref = strings.TrimPrefix(ref, "library/")

	tag := ""
	slash := strings.LastIndex(ref, "/")
	if c := strings.LastIndex(ref, ":"); c > slash {
		ref, tag = ref[:c], ref[c+1:]
	}
	if tag == "" && digest == "" {
		tag = "latest"
	}
	out := strings.ToLower(ref)
	if tag != "" {
		out += ":" + tag
	}
	return out + digest
}

// ---- severity & redaction -----------------------------------------------

var criticalEnvTriggers = []string{"PASSWORD", "SECRET", "KEY", "TOKEN", "DATABASE", "DB"}

// SeverityForEnvKey is critical for credentials and database settings.
func SeverityForEnvKey(key string) string {
	up := strings.ToUpper(key)
	for _, t := range criticalEnvTriggers {
		if strings.Contains(up, t) {
			return model.SevCritical
		}
	}
	return model.SevWarning
}

var secretKeyTriggers = []string{
	"PASSWORD", "PASSWD", "SECRET", "TOKEN", "KEY", "PRIVATE", "CREDENTIAL",
	"AUTH", "DSN", "SALT", "CONNECTION_STRING", "DATABASE_URL", "REDIS_URL",
	"MONGO_URI", "MONGODB_URI",
}

var urlCredentials = regexp.MustCompile(`://[^/\s:@]+:[^@\s]+@`)

// IsSecret reports whether an env var's value must never be stored or shown.
func IsSecret(key, value string) bool {
	up := strings.ToUpper(key)
	for _, t := range secretKeyTriggers {
		if strings.Contains(up, t) {
			return true
		}
	}
	return urlCredentials.MatchString(value)
}

// Redact masks secret values for display, storage and LLM prompts.
func Redact(key, value string) string {
	if IsSecret(key, value) {
		return "<redacted>"
	}
	return value
}

// RedactStates returns a copy of the containers with secret env values masked.
func RedactStates(in []model.ContainerState) []model.ContainerState {
	out := make([]model.ContainerState, len(in))
	for i, c := range in {
		env := make(map[string]string, len(c.Env))
		for k, v := range c.Env {
			env[k] = Redact(k, v)
		}
		c.Env = env
		out[i] = c
	}
	return out
}
