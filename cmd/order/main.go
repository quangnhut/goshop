// Command order runs order-service.
package main

import (
	"context"

	"golang.org/x/sync/errgroup"

	orderv1 "github.com/quangnhut/goshop/gen/goshop/order/v1"
	productv1 "github.com/quangnhut/goshop/gen/goshop/product/v1"
	"github.com/quangnhut/goshop/internal/order"
	"github.com/quangnhut/goshop/internal/platform/app"
	"github.com/quangnhut/goshop/internal/platform/auth"
	"github.com/quangnhut/goshop/internal/platform/config"
	"github.com/quangnhut/goshop/internal/platform/grpcx"
	"github.com/quangnhut/goshop/internal/platform/postgres"
	"github.com/quangnhut/goshop/internal/platform/redisx"
)

func main() {
	app.Main("order", serve, map[string]app.Command{"migrate": migrate})
}

func migrate(ctx context.Context, _ []string) error {
	var env config.Env
	url := env.Required("DATABASE_URL")
	if err := env.Err(); err != nil {
		return err
	}
	return postgres.Migrate(ctx, url, order.Migrations())
}

func serve(ctx context.Context, health *app.Health) error {
	var env config.Env
	var (
		addr        = env.String("GRPC_ADDR", ":50051")
		dbURL       = env.Required("DATABASE_URL")
		redisURL    = env.Required("REDIS_URL")
		productAddr = env.Required("PRODUCT_ADDR")
		secret      = env.Secret("INTERNAL_AUTH_SECRET")
	)
	if err := env.Err(); err != nil {
		return err
	}
	internal, err := auth.NewInternal(secret, "order")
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
	conn, err := grpcx.Dial(productAddr, internal)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	repo := order.NewRepository(pool)
	svc := order.NewService(repo, order.NewRemoteCatalog(productv1.NewProductServiceClient(conn)))
	srv := grpcx.NewServer(internal)
	orderv1.RegisterOrderServiceServer(srv, order.NewServer(svc))

	// Redis is not a readiness check: events wait in the outbox while it is down.
	health.Ready(map[string]app.Check{"database": pool.Ping})
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return grpcx.Serve(ctx, srv, addr) })
	g.Go(func() error { return order.RunRelay(ctx, repo, rdb) })
	g.Go(func() error { return order.RunReconciler(ctx, svc) })
	return g.Wait()
}
