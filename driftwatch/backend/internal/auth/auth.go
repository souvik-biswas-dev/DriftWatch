// Package auth issues and verifies DriftWatch session JWTs (HS256, 24h).
package auth

import (
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	issuer = "driftwatch"
	ttl    = 24 * time.Hour
)

type claims struct {
	UID string `json:"uid"`
	jwt.RegisteredClaims
}

// Issue mints a session token for a user id.
func Issue(userID, secret string) (token string, expires time.Time, err error) {
	now := time.Now()
	expires = now.Add(ttl)
	t := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{
		UID: userID,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: issuer, IssuedAt: jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(expires),
		},
	})
	token, err = t.SignedString([]byte(secret))
	return token, expires, err
}

// Verify checks signature, expiry and issuer and returns the user id. Only HS256
// is accepted, which is what stops an attacker swapping in alg "none".
func Verify(token, secret string) (string, error) {
	var c claims
	_, err := jwt.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return []byte(secret), nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(issuer), jwt.WithExpirationRequired())
	if err != nil {
		return "", err
	}
	if c.UID == "" {
		return "", errors.New("token has no uid")
	}
	return c.UID, nil
}
