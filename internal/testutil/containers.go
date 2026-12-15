package testutil

import (
	"context"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	"github.com/quangnhut/goshop/internal/platform/postgres"
	"github.com/quangnhut/goshop/internal/platform/redisx"
)

// Servers come from TEST_DATABASE_URL and TEST_REDIS_URL (as in CI) or, when those are
// unset, from containers started once per test binary and removed by Testcontainers.
var (
	postgresURL = sync.OnceValues(func() (string, error) {
		if u := os.Getenv("TEST_DATABASE_URL"); u != "" {
			return u, nil
		}
		ctx := context.Background()
		c, err := tcpostgres.Run(ctx, "postgres:17", tcpostgres.BasicWaitStrategies())
		if err != nil {
			return "", err
		}
		return c.ConnectionString(ctx, "sslmode=disable")
	})
	redisURL = sync.OnceValues(func() (string, error) {
		if u := os.Getenv("TEST_REDIS_URL"); u != "" {
			return u, nil
		}
		ctx := context.Background()
		c, err := tcredis.Run(ctx, "redis:8.12.2-alpine")
		if err != nil {
			return "", err
		}
		return c.ConnectionString(ctx)
	})
)

func integration(t testing.TB) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test")
	}
	if os.Getenv("TEST_DATABASE_URL") == "" {
		if tt, ok := t.(*testing.T); ok {
			testcontainers.SkipIfProviderIsNotHealthy(tt)
		}
	}
}

// Postgres returns a pool on a new database with the given migrations applied.
func Postgres(t testing.TB, migrations fs.FS) *pgxpool.Pool {
	t.Helper()
	integration(t)
	ctx := context.Background()
	admin, err := postgresURL()
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	name := "test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	if err := postgres.Migrate(ctx, u.String(), migrations); err != nil {
		t.Fatal(err)
	}
	pool, err := postgres.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		if conn, err := pgx.Connect(ctx, admin); err == nil {
			_, _ = conn.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
			_ = conn.Close(ctx)
		}
	})
	return pool
}

// Redis returns a client on an emptied logical database. Packages run in parallel, so
// each has to use its own db number.
func Redis(t testing.TB, db int) *redis.Client {
	t.Helper()
	integration(t)
	raw, err := redisURL()
	if err != nil {
		t.Fatalf("start redis: %v", err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = fmt.Sprintf("/%d", db)
	rdb, err := redisx.Open(u.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := rdb.FlushDB(context.Background()).Err(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}
