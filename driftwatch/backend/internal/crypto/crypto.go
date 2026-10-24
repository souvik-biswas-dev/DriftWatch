// Package crypto encrypts small secrets (GitHub tokens, cached live state) at
// rest with AES-256-GCM. The key is SHA-256(passphrase).
//
// Wire format: "enc:v1:" + base64(nonce || ciphertext || tag). This is the same
// layout the earlier implementations used, so existing database rows keep
// decrypting. Values without the prefix are treated as legacy plaintext.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
)

const prefix = "enc:v1:"

// Box seals and opens secrets. The zero-key Box is a plaintext passthrough
// (dev only); check Enabled().
type Box struct{ aead cipher.AEAD }

// New derives the AES-256 key from a passphrase. Empty passphrase disables
// encryption.
func New(passphrase string) (*Box, error) {
	if passphrase == "" {
		return &Box{}, nil
	}
	key := sha256.Sum256([]byte(passphrase))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Enabled reports whether a key is configured.
func (b *Box) Enabled() bool { return b != nil && b.aead != nil }

// Encrypt returns an "enc:v1:" ciphertext (plaintext unchanged when disabled).
func (b *Box) Encrypt(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	if !b.Enabled() {
		return plain, nil
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := b.aead.Seal(nonce, nonce, []byte(plain), nil) // nonce || ct || tag
	return prefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt reverses Encrypt. Non-prefixed input is returned as-is.
func (b *Box) Decrypt(s string) (string, error) {
	if !strings.HasPrefix(s, prefix) {
		return s, nil
	}
	if !b.Enabled() {
		return "", errors.New("crypto: ENCRYPTION_KEY required to decrypt a stored secret")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, prefix))
	if err != nil {
		return "", err
	}
	ns := b.aead.NonceSize()
	if len(raw) < ns+b.aead.Overhead() {
		return "", errors.New("crypto: ciphertext too short")
	}
	plain, err := b.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", errors.New("crypto: decrypt failed (wrong ENCRYPTION_KEY?)")
	}
	return string(plain), nil
}
