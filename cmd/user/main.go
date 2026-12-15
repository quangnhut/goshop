// Command user runs user-service.
package main

import (
	"context"
	"log/slog"
	"time"

	"golang.org/x/sync/errgroup"

	userv1 "github.com/quangnhut/goshop/gen/goshop/user/v1"
	"github.com/quangnhut/goshop/internal/platform/app"
	"github.com/quangnhut/goshop/internal/platform/auth"
	"github.com/quangnhut/goshop/internal/platform/config"
	"github.com/quangnhut/goshop/internal/platform/grpcx"
	"github.com/quangnhut/goshop/internal/platform/postgres"
	"github.com/quangnhut/goshop/internal/platform/telemetry"
	"github.com/quangnhut/goshop/internal/user"
)

const (
	bcryptCost    = 12
	tokenCleanup  = time.Hour
	defaultAccess = 15 * time.Minute
)

func main() {
	app.Main("user", serve, map[string]app.Command{"migrate": migrate})
}

// migrate updates the schema and creates the first admin from ADMIN_EMAIL and ADMIN_PASSWORD.
func migrate(ctx context.Context, _ []string) error {
	var env config.Env
	url := env.Required("DATABASE_URL")
	email, password := env.String("ADMIN_EMAIL", ""), env.String("ADMIN_PASSWORD", "")
	if err := env.Err(); err != nil {
		return err
	}
	if err := postgres.Migrate(ctx, url, user.Migrations()); err != nil {
		return err
	}
	if email == "" || password == "" {
		return nil
	}
	hash, err := user.HashPassword(password, bcryptCost)
	if err != nil {
		return err
	}
	pool, err := postgres.Connect(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	return user.NewRepository(pool).EnsureAdmin(ctx, user.NormalizeEmail(email), hash)
}

func serve(ctx context.Context, health *app.Health) error {
	var env config.Env
	var (
		addr       = env.String("GRPC_ADDR", ":50051")
		dbURL      = env.Required("DATABASE_URL")
		privateKey = env.Secret("JWT_PRIVATE_KEY")
		secret     = env.Secret("INTERNAL_AUTH_SECRET")
		accessTTL  = env.Duration("ACCESS_TOKEN_TTL", defaultAccess)
		refreshTTL = env.Duration("REFRESH_TOKEN_TTL", 30*24*time.Hour)
	)
	if err := env.Err(); err != nil {
		return err
	}
	issuer, err := auth.NewIssuer(privateKey, accessTTL)
	if err != nil {
		return err
	}
	internal, err := auth.NewInternal(secret, "user")
	if err != nil {
		return err
	}
	pool, err := postgres.Connect(ctx, dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	repo := user.NewRepository(pool)
	svc, err := user.NewService(repo, issuer, refreshTTL, bcryptCost)
	if err != nil {
		return err
	}
	srv := grpcx.NewServer(internal)
	userv1.RegisterUserServiceServer(srv, user.NewServer(svc))

	health.Ready(map[string]app.Check{"database": pool.Ping})
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return grpcx.Serve(ctx, srv, addr) })
	g.Go(func() error {
		tick := time.NewTicker(tokenCleanup)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-tick.C:
				if n, err := repo.DeleteExpiredTokens(telemetry.Untraced(ctx)); err != nil {
					slog.Error("token cleanup failed", "error", err)
				} else if n > 0 {
					slog.Info("deleted expired tokens", "count", n)
				}
			}
		}
	})
	return g.Wait()
}
