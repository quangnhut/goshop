package user

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quangnhut/goshop/internal/platform/postgres"
	"github.com/quangnhut/goshop/internal/user/db"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations returns the schema of this service.
func Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations") // cannot fail: the path is embedded above
	return sub
}

// Repository is the PostgreSQL Store.
type Repository struct {
	pool *pgxpool.Pool
	q    *db.Queries
}

// NewRepository returns a Repository.
func NewRepository(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool, q: db.New(pool)} }

// CreateUser implements Store.
func (r *Repository) CreateUser(ctx context.Context, p db.CreateUserParams) (db.User, error) {
	u, err := r.q.CreateUser(ctx, p)
	if postgres.IsUniqueViolation(err) {
		return db.User{}, ErrEmailTaken
	}
	return u, err
}

// EnsureAdmin creates the first administrator unless the email already exists.
func (r *Repository) EnsureAdmin(ctx context.Context, email, passwordHash string) error {
	return r.q.EnsureAdmin(ctx, db.EnsureAdminParams{ID: uuid.New(), Email: email, PasswordHash: passwordHash})
}

// UserByEmail implements Store.
func (r *Repository) UserByEmail(ctx context.Context, email string) (db.User, error) {
	u, err := r.q.GetUserByEmail(ctx, email)
	return u, notFound(err, ErrNotFound)
}

// User implements Store.
func (r *Repository) User(ctx context.Context, id uuid.UUID) (db.User, error) {
	u, err := r.q.GetUser(ctx, id)
	return u, notFound(err, ErrNotFound)
}

// UpdateName implements Store.
func (r *Repository) UpdateName(ctx context.Context, id uuid.UUID, name string) (db.User, error) {
	u, err := r.q.UpdateUserName(ctx, db.UpdateUserNameParams{ID: id, Name: name})
	return u, notFound(err, ErrNotFound)
}

// SaveToken implements Store.
func (r *Repository) SaveToken(ctx context.Context, t db.CreateRefreshTokenParams) error {
	return r.q.CreateRefreshToken(ctx, t)
}

// RotateToken implements Store.
func (r *Repository) RotateToken(ctx context.Context, oldHash, newHash []byte, expiresAt time.Time) (db.User, error) {
	var (
		u      db.User
		reused bool
	)
	err := postgres.InTx(ctx, r.pool, func(tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		// The row lock makes two simultaneous uses of one token run in turn.
		old, err := q.GetRefreshTokenForUpdate(ctx, oldHash)
		if err != nil {
			return notFound(err, ErrInvalidToken)
		}
		if old.UsedAt != nil {
			reused = true // return nil, so that the revocation is committed
			return q.DeleteTokenFamily(ctx, old.FamilyID)
		}
		if time.Now().After(old.ExpiresAt) {
			return ErrInvalidToken
		}
		if err := q.MarkRefreshTokenUsed(ctx, oldHash); err != nil {
			return err
		}
		if err := q.CreateRefreshToken(ctx, db.CreateRefreshTokenParams{
			TokenHash: newHash, UserID: old.UserID, FamilyID: old.FamilyID, ExpiresAt: expiresAt,
		}); err != nil {
			return err
		}
		u, err = q.GetUser(ctx, old.UserID)
		return err
	})
	if err == nil && reused {
		err = errTokenReused
	}
	return u, err
}

// RevokeFamily implements Store.
func (r *Repository) RevokeFamily(ctx context.Context, hash []byte) error {
	return r.q.DeleteTokenFamilyByHash(ctx, hash)
}

// DeleteExpiredTokens removes tokens that can no longer be used.
func (r *Repository) DeleteExpiredTokens(ctx context.Context) (int64, error) {
	return r.q.DeleteExpiredTokens(ctx)
}

func notFound(err, replacement error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return replacement
	}
	return err
}
