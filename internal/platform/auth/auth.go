// Package auth issues and verifies the two kinds of tokens GoShop uses:
//
//   - user access tokens, signed with Ed25519 by user-service. The gateway only holds
//     the public key, so it can check tokens but never create them;
//   - internal tokens, signed with a shared secret and valid for a minute, which
//     prove that a gRPC call comes from another GoShop service.
package auth

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	userIssuer       = "goshop-user"
	userAudience     = "goshop-api"
	internalAudience = "goshop-internal"
	internalTTL      = time.Minute
	minSecretLen     = 32
)

// Roles a user can have.
const (
	RoleCustomer = "customer"
	RoleAdmin    = "admin"
)

// Identity is the authenticated user.
type Identity struct {
	UserID string
	Role   string
}

type userClaims struct {
	Role string `json:"role"`
	jwt.RegisteredClaims
}

// Issuer signs user access tokens.
type Issuer struct {
	key ed25519.PrivateKey
	ttl time.Duration
}

// NewIssuer parses a PKCS#8 PEM Ed25519 private key.
func NewIssuer(privatePEM string, ttl time.Duration) (*Issuer, error) {
	key, err := jwt.ParseEdPrivateKeyFromPEM([]byte(privatePEM))
	if err != nil {
		return nil, fmt.Errorf("parse JWT private key: %w", err)
	}
	ed, ok := key.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("JWT private key is not Ed25519")
	}
	return &Issuer{key: ed, ttl: ttl}, nil
}

// TTL is how long access tokens stay valid.
func (i *Issuer) TTL() time.Duration { return i.ttl }

// Issue signs an access token for id.
func (i *Issuer) Issue(id Identity) (string, error) {
	now := time.Now()
	return jwt.NewWithClaims(jwt.SigningMethodEdDSA, userClaims{
		Role: id.Role,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   id.UserID,
			Issuer:    userIssuer,
			Audience:  jwt.ClaimStrings{userAudience},
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(i.ttl)),
		},
	}).SignedString(i.key)
}

// Verifier checks user access tokens.
type Verifier struct {
	key    any
	parser *jwt.Parser
}

// NewVerifier parses a PKIX PEM Ed25519 public key.
func NewVerifier(publicPEM string) (*Verifier, error) {
	key, err := jwt.ParseEdPublicKeyFromPEM([]byte(publicPEM))
	if err != nil {
		return nil, fmt.Errorf("parse JWT public key: %w", err)
	}
	return &Verifier{key: key, parser: jwt.NewParser(
		// Pinning the algorithm stops "alg: none" and HMAC-confusion attacks.
		jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
		jwt.WithIssuer(userIssuer),
		jwt.WithAudience(userAudience),
		jwt.WithExpirationRequired(),
	)}, nil
}

// Verify returns the identity inside a valid access token.
func (v *Verifier) Verify(token string) (Identity, error) {
	var c userClaims
	if _, err := v.parser.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return v.key, nil }); err != nil {
		return Identity{}, err
	}
	return Identity{UserID: c.Subject, Role: c.Role}, nil
}

// Internal signs and checks service-to-service tokens.
type Internal struct {
	secret  []byte
	service string
	parser  *jwt.Parser
}

// NewInternal returns an Internal for the named service.
func NewInternal(secret, service string) (*Internal, error) {
	if len(secret) < minSecretLen {
		return nil, fmt.Errorf("internal auth secret must be at least %d characters", minSecretLen)
	}
	return &Internal{secret: []byte(secret), service: service, parser: jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithAudience(internalAudience),
		jwt.WithExpirationRequired(),
	)}, nil
}

// Issue returns a short-lived token naming this service as the caller.
func (i *Internal) Issue() (string, error) {
	now := time.Now()
	return jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Issuer:    i.service,
		Audience:  jwt.ClaimStrings{internalAudience},
		ExpiresAt: jwt.NewNumericDate(now.Add(internalTTL)),
	}).SignedString(i.secret)
}

// Verify returns the name of the calling service.
func (i *Internal) Verify(token string) (string, error) {
	var c jwt.RegisteredClaims
	if _, err := i.parser.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return i.secret, nil }); err != nil {
		return "", err
	}
	return c.Issuer, nil
}
