package model

import "testing"

func TestStateHashIgnoresOrderAndCapturedAt(t *testing.T) {
	a := []ContainerState{
		{Name: "b", Image: "x", Env: map[string]string{"B": "2", "A": "1"}, Ports: []string{"2:2/tcp", "1:1/tcp"}},
		{Name: "a", Image: "y", Env: map[string]string{}},
	}
	b := []ContainerState{
		{Name: "a", Image: "y", Env: nil, Ports: nil},
		{Name: "b", Image: "x", Env: map[string]string{"A": "1", "B": "2"}, Ports: []string{"1:1/tcp", "2:2/tcp"}},
	}
	if StateHash(a, nil) != StateHash(b, nil) {
		t.Fatal("hash must not depend on container/port ordering or nil-vs-empty")
	}
	b[1].Image = "z"
	if StateHash(a, nil) == StateHash(b, nil) {
		t.Fatal("hash must change when state changes")
	}
	// The declared half participates too (a git change must change the hash).
	if StateHash(a, a) == StateHash(a, nil) {
		t.Fatal("declared state must be part of the hash")
	}
}

func TestFingerprintOrderIndependent(t *testing.T) {
	d1 := Drift{Type: TypeMissing, Container: "a"}
	d2 := Drift{Type: TypeExtra, Container: "b"}
	if Fingerprint([]Drift{d1, d2}) != Fingerprint([]Drift{d2, d1}) {
		t.Fatal("fingerprint must be order independent")
	}
	if Fingerprint([]Drift{d1}) == Fingerprint([]Drift{d1, d2}) {
		t.Fatal("fingerprint must change with the drift set")
	}
}
