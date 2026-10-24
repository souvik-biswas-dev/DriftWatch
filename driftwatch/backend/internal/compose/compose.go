// Package compose parses a docker-compose.yml into the same ContainerState
// shape the agent pushes, so declared and live state can be diffed directly.
package compose

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/souvik-biswas-dev/driftwatch/internal/model"
	"github.com/souvik-biswas-dev/driftwatch/internal/ports"
)

// Parse parses compose YAML. vars supplies values for ${VAR} interpolation
// (typically the repo's .env); references it cannot resolve are recorded in
// ContainerState.Unresolved and skipped by the diff.
//
// Services are skipped when they would not be started by a plain
// `docker compose up`: those with `profiles`, or `deploy.replicas: 0`.
func Parse(raw []byte, vars map[string]string) ([]model.ContainerState, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse compose yaml: %w", err)
	}
	if doc.Kind == 0 {
		return nil, nil // empty file
	}
	root, _ := toAny(&doc).(map[string]any)
	services, _ := root["services"].(map[string]any)

	names := make([]string, 0, len(services))
	for n := range services {
		names = append(names, n)
	}
	sort.Strings(names)

	out := make([]model.ContainerState, 0, len(names))
	for _, name := range names {
		svc, _ := services[name].(map[string]any)
		if svc == nil {
			svc = map[string]any{}
		}
		if p, ok := svc["profiles"].([]any); ok && len(p) > 0 {
			continue
		}
		if d, ok := svc["deploy"].(map[string]any); ok {
			if r, ok := d["replicas"].(string); ok && strings.TrimSpace(r) == "0" {
				continue
			}
		}
		out = append(out, buildService(name, svc, vars))
	}
	return out, nil
}

func buildService(name string, svc map[string]any, vars map[string]string) model.ContainerState {
	cs := model.ContainerState{Name: name, Running: true, Env: map[string]string{}, Ports: []string{}}
	var unresolved []string

	if s, ok := svc["image"].(string); ok {
		if v, ok := Interpolate(s, vars); ok {
			cs.Image = strings.TrimSpace(v)
		} else {
			unresolved = append(unresolved, "image")
		}
	}
	if s, ok := svc["container_name"].(string); ok {
		if v, ok := Interpolate(s, vars); ok {
			cs.ContainerName = strings.TrimSpace(v)
		}
	}
	if s, ok := svc["restart"].(string); ok {
		cs.Restart = strings.TrimSpace(s)
	}

	switch env := svc["environment"].(type) {
	case map[string]any:
		for k, v := range env {
			s, isStr := v.(string)
			if !isStr { // null: inherited from the host environment
				unresolved = append(unresolved, "env:"+k)
				continue
			}
			if val, ok := Interpolate(s, vars); ok {
				cs.Env[k] = val
			} else {
				unresolved = append(unresolved, "env:"+k)
			}
		}
	case []any:
		for _, item := range env {
			s, ok := item.(string)
			if !ok {
				continue
			}
			k, v, hasEq := strings.Cut(s, "=")
			if !hasEq { // bare KEY: inherited from the host environment
				unresolved = append(unresolved, "env:"+k)
				continue
			}
			if val, ok := Interpolate(v, vars); ok {
				cs.Env[k] = val
			} else {
				unresolved = append(unresolved, "env:"+k)
			}
		}
	}

	var specs []string
	if list, ok := svc["ports"].([]any); ok {
		for _, p := range list {
			switch v := p.(type) {
			case string:
				if val, ok := Interpolate(v, vars); ok {
					specs = append(specs, val)
				}
			case map[string]any: // long syntax
				specs = append(specs, longPort(v, vars))
			}
		}
	}
	cs.Ports = ports.Normalize(specs)

	sort.Strings(unresolved)
	cs.Unresolved = unresolved
	return cs
}

// longPort turns {target, published, protocol} into "published:target/proto".
func longPort(m map[string]any, vars map[string]string) string {
	get := func(k string) string {
		s, _ := m[k].(string)
		v, ok := Interpolate(s, vars)
		if !ok {
			return ""
		}
		return strings.TrimSpace(v)
	}
	pub, target, proto := get("published"), get("target"), get("protocol")
	if pub == "" || target == "" {
		return ""
	}
	if proto == "" {
		proto = "tcp"
	}
	return pub + ":" + target + "/" + proto
}

// toAny converts a yaml.Node tree into maps, slices and RAW scalar strings.
// Keeping scalars as the text the author wrote avoids YAML's type coercion
// (1.0 -> 1, no -> false) and resolves anchors/aliases and "<<" merge keys.
func toAny(n *yaml.Node) any {
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil
		}
		return toAny(n.Content[0])
	case yaml.AliasNode:
		return toAny(n.Alias)
	case yaml.ScalarNode:
		if n.Tag == "!!null" {
			return nil
		}
		return n.Value
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			out = append(out, toAny(c))
		}
		return out
	case yaml.MappingNode:
		out := map[string]any{}
		var merges []map[string]any
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Tag == "!!merge" || k.Value == "<<" {
				switch m := toAny(v).(type) {
				case map[string]any:
					merges = append(merges, m)
				case []any:
					for _, e := range m {
						if mm, ok := e.(map[string]any); ok {
							merges = append(merges, mm)
						}
					}
				}
				continue
			}
			out[k.Value] = toAny(v)
		}
		for _, m := range merges { // explicit keys win over merged ones
			for k, v := range m {
				if _, exists := out[k]; !exists {
					out[k] = v
				}
			}
		}
		return out
	}
	return nil
}
