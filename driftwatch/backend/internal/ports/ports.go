// Package ports normalizes Docker/compose port mappings to one canonical form
// so "127.0.0.1:8080:80", "8080:80/tcp" and Docker's own binding data all
// compare equal.
package ports

import (
	"sort"
	"strconv"
	"strings"
)

const maxExpand = 1024

// Canon renders "hostPort:containerPort/proto".
func Canon(host, container int, proto string) string {
	if proto == "" {
		proto = "tcp"
	}
	return strconv.Itoa(host) + ":" + strconv.Itoa(container) + "/" + strings.ToLower(proto)
}

// ParseSpec parses a compose short-syntax port spec into canonical mappings.
//
// Supported: "8080:80", "8080:80/udp", "127.0.0.1:8080:80", "[::1]:8080:80",
// and equal-length ranges "8000-8002:9000-9002". Container-only specs ("80"),
// dynamic host ports ("127.0.0.1::80") and ambiguous ranges return nil: there
// is no fixed host port to compare.
func ParseSpec(spec string) []string {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil
	}
	proto := "tcp"
	if i := strings.LastIndex(spec, "/"); i >= 0 {
		if p := strings.ToLower(strings.TrimSpace(spec[i+1:])); p != "" {
			proto = p
		}
		spec = spec[:i]
	}
	if strings.HasPrefix(spec, "[") { // bracketed IPv6 host IP
		j := strings.Index(spec, "]")
		if j < 0 {
			return nil
		}
		spec = strings.TrimPrefix(spec[j+1:], ":")
		spec = "ip:" + spec // normalize to the 3-part shape below
	}
	parts := strings.Split(spec, ":")
	var host, cont string
	switch len(parts) {
	case 2:
		host, cont = parts[0], parts[1]
	case 3:
		host, cont = parts[1], parts[2]
	default:
		return nil // container-only or malformed
	}
	hlo, hhi, ok1 := parseRange(host)
	clo, chi, ok2 := parseRange(cont)
	if !ok1 || !ok2 || hhi-hlo != chi-clo || hhi-hlo >= maxExpand {
		return nil
	}
	out := make([]string, 0, hhi-hlo+1)
	for i := 0; i <= hhi-hlo; i++ {
		out = append(out, Canon(hlo+i, clo+i, proto))
	}
	return out
}

// Normalize canonicalizes a list of port strings from any source (including
// older agents that sent "8080:80" or "0:3000"), dropping unpublished entries,
// de-duplicating and sorting.
func Normalize(list []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range list {
		for _, c := range ParseSpec(s) {
			if strings.HasPrefix(c, "0:") { // docker reports 0 for unpublished
				continue
			}
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	sort.Strings(out)
	return out
}

func parseRange(s string) (lo, hi int, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, 0, false
	}
	a, b, isRange := strings.Cut(s, "-")
	lo, err := strconv.Atoi(a)
	if err != nil || lo < 1 || lo > 65535 {
		return 0, 0, false
	}
	if !isRange {
		return lo, lo, true
	}
	hi, err = strconv.Atoi(b)
	if err != nil || hi < lo || hi > 65535 {
		return 0, 0, false
	}
	return lo, hi, true
}
