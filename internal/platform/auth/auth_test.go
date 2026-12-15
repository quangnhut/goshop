package auth_test

import (
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/quangnhut/goshop/internal/platform/auth"
	"github.com/quangnhut/goshop/internal/testutil"
)

func TestUserTokens(t *testing.T) {
	priv, pub := testutil.Keys(t)
	otherPriv, _ := testutil.Keys(t)
	verifier, err := auth.NewVerifier(pub)
	if err != nil {
		t.Fatal(err)
	}
	issue := func(key string, ttl time.Duration) string {
		iss, err := auth.NewIssuer(key, ttl)
		if err != nil {
			t.Fatal(err)
		}
		tok, err := iss.Issue(auth.Identity{UserID: "u1", Role: auth.RoleAdmin})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	claims := jwt.MapClaims{"sub": "u1", "role": "admin", "iss": "goshop-user", "aud": "goshop-api", "exp": time.Now().Add(time.Hour).Unix()}
	none, _ := jwt.NewWithClaims(jwt.SigningMethodNone, claims).SignedString(jwt.UnsafeAllowNoneSignatureType)
	// Algorithm confusion: an HMAC keyed with the public key.
	confused, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(pub))

	tests := map[string]struct {
		token string
		ok    bool
	}{
		"valid":          {issue(priv, time.Minute), true},
		"expired":        {issue(priv, -time.Minute), false},
		"wrong key":      {issue(otherPriv, time.Minute), false},
		"alg none":       {none, false},
		"alg confusion":  {confused, false},
		"not a token":    {"hello", false},
		"empty":          {"", false},
		"tampered claim": {strings.Replace(issue(priv, time.Minute), ".", ".e", 1), false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			id, err := verifier.Verify(tt.token)
			if (err == nil) != tt.ok {
				t.Fatalf("Verify error = %v, want ok=%v", err, tt.ok)
			}
			if tt.ok && (id.UserID != "u1" || id.Role != auth.RoleAdmin) {
				t.Errorf("identity = %+v", id)
			}
		})
	}
}

func TestInternalTokens(t *testing.T) {
	a, err := auth.NewInternal(strings.Repeat("a", 32), "gateway")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := auth.NewInternal(strings.Repeat("b", 32), "intruder")
	tok, _ := a.Issue()
	if svc, err := a.Verify(tok); err != nil || svc != "gateway" {
		t.Errorf("Verify = %q, %v", svc, err)
	}
	if _, err := b.Verify(tok); err == nil {
		t.Error("token signed with another secret was accepted")
	}
	if _, err := auth.NewInternal("short", "x"); err == nil {
		t.Error("short secret was accepted")
	}
}
