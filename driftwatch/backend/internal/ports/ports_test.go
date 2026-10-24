package ports

import (
	"reflect"
	"testing"
)

func TestParseSpec(t *testing.T) {
	cases := map[string][]string{
		"8080:80":             {"8080:80/tcp"},
		"127.0.0.1:8080:80":   {"8080:80/tcp"},
		"8080:80/udp":         {"8080:80/udp"},
		"[::1]:8080:80":       {"8080:80/tcp"},
		"8000-8002:9000-9002": {"8000:9000/tcp", "8001:9001/tcp", "8002:9002/tcp"},
		"80":                  nil, // container-only: dynamic host port
		"127.0.0.1::80":       nil,
		"8000-8002:80":        nil, // ambiguous range
		"":                    nil,
		"abc:def":             nil,
		"0:3000":              nil,
		"443:443/TCP":         {"443:443/tcp"},
	}
	for in, want := range cases {
		if got := ParseSpec(in); !reflect.DeepEqual(got, want) {
			t.Errorf("ParseSpec(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestNormalizeDedupesAndSorts(t *testing.T) {
	got := Normalize([]string{"8080:80", "127.0.0.1:8080:80", "0:3000", "22:22/tcp", "80"})
	want := []string{"22:22/tcp", "8080:80/tcp"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}
