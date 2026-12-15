// Command product runs product-service.
package main

import (
	"context"
	"time"

	productv1 "github.com/quangnhut/goshop/gen/goshop/product/v1"
	"github.com/quangnhut/goshop/internal/platform/app"
	"github.com/quangnhut/goshop/internal/platform/auth"
	"github.com/quangnhut/goshop/internal/platform/config"
	"github.com/quangnhut/goshop/internal/platform/grpcx"
	"github.com/quangnhut/goshop/internal/platform/postgres"
	"github.com/quangnhut/goshop/internal/platform/redisx"
	"github.com/quangnhut/goshop/internal/product"
)

func main() {
	app.Main("product", serve, map[string]app.Command{"migrate": migrate})
}

func migrate(ctx context.Context, _ []string) error {
	var env config.Env
	url := env.Required("DATABASE_URL")
	if err := env.Err(); err != nil {
		return err
	}
	return postgres.Migrate(ctx, url, product.Migrations())
}

func serve(ctx context.Context, health *app.Health) error {
	var env config.Env
	var (
		addr     = env.String("GRPC_ADDR", ":50051")
		dbURL    = env.Required("DATABASE_URL")
		redisURL = env.Required("REDIS_URL")
		secret   = env.Secret("INTERNAL_AUTH_SECRET")
		cacheTTL = env.Duration("PRODUCT_CACHE_TTL", time.Minute)
	)
	if err := env.Err(); err != nil {
		return err
	}
	internal, err := auth.NewInternal(secret, "product")
	if err != nil {
		return err
	}
	pool, err := postgres.Connect(ctx, dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	rdb, err := redisx.Open(redisURL)
	if err != nil {
		return err
	}
	defer func() { _ = rdb.Close() }()

	svc := product.NewService(product.NewRepository(pool), product.NewRedisCache(rdb, cacheTTL))
	srv := grpcx.NewServer(internal)
	productv1.RegisterProductServiceServer(srv, product.NewServer(svc))

	// Redis is not a readiness check: the catalog works without its cache.
	health.Ready(map[string]app.Check{"database": pool.Ping})
	return grpcx.Serve(ctx, srv, addr)
}
