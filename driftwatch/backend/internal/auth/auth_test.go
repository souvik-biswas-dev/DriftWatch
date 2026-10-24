package auth

import (
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

func TestIssueVerify(t *testing.T) {
	tok, _, err := Issue("user-1", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if uid, err := Verify(tok, "s3cret"); err != nil || uid != "user-1" {
		t.Fatalf("verify: %q %v", uid, err)
	}
	if _, err := Verify(tok, "other"); err == nil {
		t.Fatal("wrong secret must fail")
	}
}

func TestRejectsNoneAlgAndMissingUID(t *testing.T) {
	none := jwt.NewWithClaims(jwt.SigningMethodNone, claims{UID: "x", RegisteredClaims: jwt.RegisteredClaims{Issuer: issuer}})
	s, _ := none.SignedString(jwt.UnsafeAllowNoneSignatureType)
	if _, err := Verify(s, "s3cret"); err == nil {
		t.Fatal("alg none must be rejected")
	}
	noUID := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{RegisteredClaims: jwt.RegisteredClaims{Issuer: issuer}})
	s2, _ := noUID.SignedString([]byte("s3cret"))
	if _, err := Verify(s2, "s3cret"); err == nil {
		t.Fatal("token without exp/uid must be rejected")
	}
}
