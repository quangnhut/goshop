package user_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/quangnhut/goshop/internal/platform/apperr"
	"github.com/quangnhut/goshop/internal/platform/auth"
	"github.com/quangnhut/goshop/internal/testutil"
	"github.com/quangnhut/goshop/internal/user"
)

func newService(t *testing.T, refreshTTL time.Duration) (*user.Service, *user.Repository, *auth.Verifier) {
	t.Helper()
	repo := user.NewRepository(testutil.Postgres(t, user.Migrations()))
	priv, pub := testutil.Keys(t)
	issuer, err := auth.NewIssuer(priv, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := auth.NewVerifier(pub)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := user.NewService(repo, issuer, refreshTTL, bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return svc, repo, verifier
}

func TestRegisterAndLogin(t *testing.T) {
	svc, _, verifier := newService(t, time.Hour)
	ctx := context.Background()
	u, err := svc.Register(ctx, " An@Example.com ", "password1", "An")
	if err != nil {
		t.Fatal(err)
	}
	if u.Email != "an@example.com" || u.Role != auth.RoleCustomer || strings.Contains(u.PasswordHash, "password1") {
		t.Errorf("stored user = %+v", u)
	}
	if _, err := svc.Register(ctx, "AN@example.com", "password1", "An"); !errors.Is(err, user.ErrEmailTaken) {
		t.Errorf("duplicate email: %v", err)
	}
	for _, pw := range []string{"short", strings.Repeat("é", 40)} { // 40 runes, but 80 bytes
		if _, err := svc.Register(ctx, "b@example.com", pw, "B"); !errors.Is(err, apperr.Invalid("")) {
			t.Errorf("password %q: %v", pw, err)
		}
	}

	tokens, err := svc.Login(ctx, "AN@example.com", "password1")
	if err != nil {
		t.Fatal(err)
	}
	if id, err := verifier.Verify(tokens.Access); err != nil || id.UserID != u.ID.String() {
		t.Errorf("access token identity = %+v, %v", id, err)
	}
	for _, c := range [][2]string{{"an@example.com", "wrong-password"}, {"nobody@example.com", "password1"}} {
		if _, err := svc.Login(ctx, c[0], c[1]); !errors.Is(err, user.ErrInvalidCredentials) {
			t.Errorf("Login(%v) = %v", c, err)
		}
	}
}

func TestRefreshRotationAndReuse(t *testing.T) {
	svc, _, _ := newService(t, time.Hour)
	ctx := context.Background()
	if _, err := svc.Register(ctx, "a@example.com", "password1", "A"); err != nil {
		t.Fatal(err)
	}
	first, err := svc.Login(ctx, "a@example.com", "password1")
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Refresh(ctx, first.Refresh)
	if err != nil {
		t.Fatal(err)
	}
	// A stolen token is replayed: it fails, and the real session is revoked too.
	if _, err := svc.Refresh(ctx, first.Refresh); !errors.Is(err, user.ErrInvalidToken) {
		t.Errorf("reused token: %v", err)
	}
	if _, err := svc.Refresh(ctx, second.Refresh); !errors.Is(err, user.ErrInvalidToken) {
		t.Errorf("token of a revoked family: %v", err)
	}
}

func TestLogoutAndExpiry(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newService(t, time.Hour)
	if _, err := svc.Register(ctx, "a@example.com", "password1", "A"); err != nil {
		t.Fatal(err)
	}
	s, err := svc.Login(ctx, "a@example.com", "password1")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Logout(ctx, s.Refresh); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Refresh(ctx, s.Refresh); !errors.Is(err, user.ErrInvalidToken) {
		t.Errorf("after logout: %v", err)
	}

	expired, repo, _ := newService(t, -time.Minute)
	if _, err := expired.Register(ctx, "a@example.com", "password1", "A"); err != nil {
		t.Fatal(err)
	}
	s, err = expired.Login(ctx, "a@example.com", "password1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := expired.Refresh(ctx, s.Refresh); !errors.Is(err, user.ErrInvalidToken) {
		t.Errorf("expired token: %v", err)
	}
	if n, err := repo.DeleteExpiredTokens(ctx); err != nil || n != 1 {
		t.Errorf("DeleteExpiredTokens = %d, %v", n, err)
	}
}

func TestProfileAndAdmin(t *testing.T) {
	svc, repo, _ := newService(t, time.Hour)
	ctx := context.Background()
	u, err := svc.Register(ctx, "a@example.com", "password1", "A")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateName(ctx, u.ID, "Anh"); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.User(ctx, u.ID); err != nil || got.Name != "Anh" {
		t.Errorf("User = %+v, %v", got, err)
	}
	hash, _ := user.HashPassword("admin-password", bcrypt.MinCost)
	for range 2 { // migrate runs on every deployment
		if err := repo.EnsureAdmin(ctx, "admin@example.com", hash); err != nil {
			t.Fatal(err)
		}
	}
	if admin, err := repo.UserByEmail(ctx, "admin@example.com"); err != nil || admin.Role != auth.RoleAdmin {
		t.Errorf("admin = %+v, %v", admin, err)
	}
}
