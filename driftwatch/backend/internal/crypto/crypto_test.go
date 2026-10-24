package crypto

import (
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	b, err := New("a long passphrase")
	if err != nil {
		t.Fatal(err)
	}
	enc, err := b.Encrypt("ghp_secrettoken")
	if err != nil || !strings.HasPrefix(enc, "enc:v1:") || strings.Contains(enc, "ghp_") {
		t.Fatalf("bad ciphertext %q err=%v", enc, err)
	}
	enc2, _ := b.Encrypt("ghp_secrettoken")
	if enc == enc2 {
		t.Fatal("nonce must be random per encryption")
	}
	if got, err := b.Decrypt(enc); err != nil || got != "ghp_secrettoken" {
		t.Fatalf("decrypt: %q %v", got, err)
	}
}

func TestWrongKeyAndTamper(t *testing.T) {
	a, _ := New("key-a")
	b, _ := New("key-b")
	enc, _ := a.Encrypt("value")
	if _, err := b.Decrypt(enc); err == nil {
		t.Fatal("wrong key must fail")
	}
	if _, err := a.Decrypt(enc[:len(enc)-4] + "AAAA"); err == nil {
		t.Fatal("tampered ciphertext must fail")
	}
	if _, err := a.Decrypt("enc:v1:AAAA"); err == nil {
		t.Fatal("short ciphertext must fail")
	}
}

func TestPlaintextModeAndLegacy(t *testing.T) {
	off, _ := New("")
	if off.Enabled() {
		t.Fatal("empty passphrase disables encryption")
	}
	if got, _ := off.Encrypt("x"); got != "x" {
		t.Fatalf("passthrough, got %q", got)
	}
	on, _ := New("k")
	if got, err := on.Decrypt("legacy-plaintext"); err != nil || got != "legacy-plaintext" {
		t.Fatalf("legacy plaintext must pass through: %q %v", got, err)
	}
	enc, _ := on.Encrypt("v")
	if _, err := off.Decrypt(enc); err == nil {
		t.Fatal("decrypting without a key must error, not return garbage")
	}
	if got, _ := on.Encrypt(""); got != "" {
		t.Fatal("empty stays empty")
	}
}
