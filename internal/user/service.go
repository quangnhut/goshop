// Package user owns accounts, credentials and sessions.
package user

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc/codes"

	"github.com/quangnhut/goshop/internal/platform/apperr"
	"github.com/quangnhut/goshop/internal/platform/auth"
	"github.com/quangnhut/goshop/internal/user/db"
)

// Errors returned by Service.
var (
	ErrEmailTaken         = apperr.New(codes.AlreadyExists, "EMAIL_TAKEN", "email is already registered")
	ErrInvalidCredentials = apperr.New(codes.Unauthenticated, "INVALID_CREDENTIALS", "wrong email or password")
	ErrInvalidToken       = apperr.New(codes.Unauthenticated, "INVALID_REFRESH_TOKEN", "refresh token is invalid or expired")
	ErrNotFound           = apperr.New(codes.NotFound, "USER_NOT_FOUND", "user not found")

	// errTokenReused is internal: callers only learn that the token is invalid.
	errTokenReused = errors.New("refresh token reused")
)

const (
	minPasswordLen = 8
	// bcrypt ignores everything after 72 bytes, so longer passwords are refused.
	maxPasswordBytes = 72
)

// Store persists users and refresh tokens.
type Store interface {
	CreateUser(ctx context.Context, u db.CreateUserParams) (db.User, error)
	UserByEmail(ctx context.Context, email string) (db.User, error)
	User(ctx context.Context, id uuid.UUID) (db.User, error)
	UpdateName(ctx context.Context, id uuid.UUID, name string) (db.User, error)
	SaveToken(ctx context.Context, t db.CreateRefreshTokenParams) error
	// RotateToken replaces oldHash with a new token of the same family. It
	// returns errTokenReused, and revokes the family, when oldHash was used before.
	RotateToken(ctx context.Context, oldHash, newHash []byte, expiresAt time.Time) (db.User, error)
	RevokeFamily(ctx context.Context, hash []byte) error
}

// Service implements the account rules.
type Service struct {
	store      Store
	issuer     *auth.Issuer
	refreshTTL time.Duration
	bcryptCost int
	dummyHash  []byte
}

// NewService returns a Service.
func NewService(store Store, issuer *auth.Issuer, refreshTTL time.Duration, bcryptCost int) (*Service, error) {
	dummy, err := bcrypt.GenerateFromPassword([]byte(rand.Text()), bcryptCost)
	if err != nil {
		return nil, fmt.Errorf("bcrypt: %w", err)
	}
	return &Service{store: store, issuer: issuer, refreshTTL: refreshTTL, bcryptCost: bcryptCost, dummyHash: dummy}, nil
}

// Tokens is what a client gets after logging in.
type Tokens struct {
	Access    string
	Refresh   string
	ExpiresIn time.Duration
}

// HashPassword checks the length limits and hashes password.
func HashPassword(password string, cost int) (string, error) {
	if len(password) < minPasswordLen || len(password) > maxPasswordBytes {
		return "", apperr.Invalid(fmt.Sprintf("password must be %d to %d bytes long", minPasswordLen, maxPasswordBytes))
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), cost)
	return string(hash), err
}

// NormalizeEmail makes addresses comparable.
func NormalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// Register creates a customer account.
func (s *Service) Register(ctx context.Context, email, password, name string) (db.User, error) {
	hash, err := HashPassword(password, s.bcryptCost)
	if err != nil {
		return db.User{}, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return db.User{}, err
	}
	return s.store.CreateUser(ctx, db.CreateUserParams{
		ID: id, Email: NormalizeEmail(email), PasswordHash: hash, Name: name, Role: auth.RoleCustomer,
	})
}

// Login checks the credentials and starts a new token family.
func (s *Service) Login(ctx context.Context, email, password string) (Tokens, error) {
	u, err := s.store.UserByEmail(ctx, NormalizeEmail(email))
	if errors.Is(err, ErrNotFound) {
		// Spend the same time as for a real account, so that response times do not
		// reveal which emails are registered.
		_ = bcrypt.CompareHashAndPassword(s.dummyHash, []byte(password))
		return Tokens{}, ErrInvalidCredentials
	}
	if err != nil {
		return Tokens{}, err
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		return Tokens{}, ErrInvalidCredentials
	}
	refresh, hash := newRefreshToken()
	err = s.store.SaveToken(ctx, db.CreateRefreshTokenParams{
		TokenHash: hash, UserID: u.ID, FamilyID: uuid.New(), ExpiresAt: time.Now().Add(s.refreshTTL),
	})
	if err != nil {
		return Tokens{}, err
	}
	return s.tokens(u, refresh)
}

// Refresh swaps a refresh token for a new pair.
func (s *Service) Refresh(ctx context.Context, token string) (Tokens, error) {
	refresh, hash := newRefreshToken()
	u, err := s.store.RotateToken(ctx, hashToken(token), hash, time.Now().Add(s.refreshTTL))
	if errors.Is(err, errTokenReused) {
		slog.WarnContext(ctx, "refresh token reused, session revoked")
		return Tokens{}, ErrInvalidToken
	}
	if err != nil {
		return Tokens{}, err
	}
	return s.tokens(u, refresh)
}

// Logout ends the session that token belongs to. Unknown tokens are ignored.
func (s *Service) Logout(ctx context.Context, token string) error {
	return s.store.RevokeFamily(ctx, hashToken(token))
}

// User returns a user by ID.
func (s *Service) User(ctx context.Context, id uuid.UUID) (db.User, error) {
	return s.store.User(ctx, id)
}

// UpdateName changes the display name.
func (s *Service) UpdateName(ctx context.Context, id uuid.UUID, name string) (db.User, error) {
	return s.store.UpdateName(ctx, id, name)
}

func (s *Service) tokens(u db.User, refresh string) (Tokens, error) {
	access, err := s.issuer.Issue(auth.Identity{UserID: u.ID.String(), Role: u.Role})
	if err != nil {
		return Tokens{}, fmt.Errorf("sign access token: %w", err)
	}
	return Tokens{Access: access, Refresh: refresh, ExpiresIn: s.issuer.TTL()}, nil
}

func newRefreshToken() (token string, hash []byte) {
	token = rand.Text() + rand.Text()
	return token, hashToken(token)
}

// hashToken uses a fast hash on purpose: tokens are random, so unlike passwords
// they cannot be guessed.
func hashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}
