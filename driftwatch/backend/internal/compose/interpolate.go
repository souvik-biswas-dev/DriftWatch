package compose

import (
	"bufio"
	"bytes"
	"strings"
)

// Interpolate expands compose-style variable references in s using vars.
//
// A reference to a variable that is NOT in vars is reported as unresolved
// (ok=false), even when it has a default (${TAG:-latest}): the real value may
// come from a shell or .env file we cannot see, so guessing would create false
// drift. When the variable IS known the usual operators apply:
//
//	${VAR}  ${VAR:-d}  ${VAR-d}  ${VAR:+r}  ${VAR+r}  ${VAR:?e}  ${VAR?e}  $VAR  $$
func Interpolate(s string, vars map[string]string) (string, bool) {
	var b strings.Builder
	ok := true
	for i := 0; i < len(s); {
		c := s[i]
		if c != '$' || i+1 >= len(s) {
			b.WriteByte(c)
			i++
			continue
		}
		n := s[i+1]
		switch {
		case n == '$':
			b.WriteByte('$')
			i += 2
		case n == '{':
			end := matchBrace(s, i+1)
			if end < 0 {
				b.WriteString(s[i:])
				i = len(s)
				continue
			}
			val, vok := evalExpr(s[i+2:end], vars)
			ok = ok && vok
			b.WriteString(val)
			i = end + 1
		case isIdentStart(n):
			j := i + 2
			for j < len(s) && isIdent(s[j]) {
				j++
			}
			v, set := vars[s[i+1:j]]
			if !set {
				ok = false
			}
			b.WriteString(v)
			i = j
		default:
			b.WriteByte('$')
			i++
		}
	}
	return b.String(), ok
}

func evalExpr(expr string, vars map[string]string) (string, bool) {
	j := 0
	for j < len(expr) && isIdent(expr[j]) {
		j++
	}
	name, rest := expr[:j], expr[j:]
	v, set := vars[name]
	if !set {
		return "", false
	}
	switch {
	case rest == "":
		return v, true
	case strings.HasPrefix(rest, ":-"):
		if v != "" {
			return v, true
		}
		return Interpolate(rest[2:], vars)
	case strings.HasPrefix(rest, "-"):
		return v, true
	case strings.HasPrefix(rest, ":+"):
		if v != "" {
			return Interpolate(rest[2:], vars)
		}
		return "", true
	case strings.HasPrefix(rest, "+"):
		return Interpolate(rest[1:], vars)
	case strings.HasPrefix(rest, ":?"):
		return v, v != ""
	case strings.HasPrefix(rest, "?"):
		return v, true
	}
	return v, false // unknown operator
}

func matchBrace(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
func isIdent(c byte) bool { return isIdentStart(c) || (c >= '0' && c <= '9') }

// ParseDotEnv parses a .env file (KEY=VALUE, comments, quotes, "export ").
func ParseDotEnv(raw []byte) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch {
		case len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"':
			v = v[1 : len(v)-1]
		case len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'':
			v = v[1 : len(v)-1]
		default:
			if i := strings.Index(v, " #"); i >= 0 {
				v = strings.TrimSpace(v[:i])
			}
		}
		if k != "" {
			out[k] = v
		}
	}
	return out
}
