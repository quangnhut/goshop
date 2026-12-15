// Command gateway runs the public REST API.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	orderv1 "github.com/quangnhut/goshop/gen/goshop/order/v1"
	productv1 "github.com/quangnhut/goshop/gen/goshop/product/v1"
	userv1 "github.com/quangnhut/goshop/gen/goshop/user/v1"
	"github.com/quangnhut/goshop/internal/gateway"
	"github.com/quangnhut/goshop/internal/platform/app"
	"github.com/quangnhut/goshop/internal/platform/auth"
	"github.com/quangnhut/goshop/internal/platform/config"
	"github.com/quangnhut/goshop/internal/platform/grpcx"
)

func main() { app.Main("gateway", serve, nil) }

func serve(ctx context.Context, health *app.Health) error {
	var env config.Env
	var (
		addr        = env.String("HTTP_ADDR", ":8080")
		userAddr    = env.Required("USER_ADDR")
		productAddr = env.Required("PRODUCT_ADDR")
		orderAddr   = env.Required("ORDER_ADDR")
		publicKey   = env.Secret("JWT_PUBLIC_KEY")
		secret      = env.Secret("INTERNAL_AUTH_SECRET")
		cfg         = gateway.Config{
			AllowedOrigins: env.List("CORS_ALLOWED_ORIGINS"),
			TrustedProxies: env.Int("TRUSTED_PROXIES", 0),
			AuthPerMinute:  env.Int("AUTH_RATE_PER_MINUTE", 10),
		}
	)
	if err := env.Err(); err != nil {
		return err
	}
	verifier, err := auth.NewVerifier(publicKey)
	if err != nil {
		return err
	}
	internal, err := auth.NewInternal(secret, "gateway")
	if err != nil {
		return err
	}
	users, err := grpcx.Dial(userAddr, internal)
	if err != nil {
		return err
	}
	defer func() { _ = users.Close() }()
	products, err := grpcx.Dial(productAddr, internal)
	if err != nil {
		return err
	}
	defer func() { _ = products.Close() }()
	orders, err := grpcx.Dial(orderAddr, internal)
	if err != nil {
		return err
	}
	defer func() { _ = orders.Close() }()

	gw := gateway.New(userv1.NewUserServiceClient(users), productv1.NewProductServiceClient(products),
		orderv1.NewOrderServiceClient(orders), verifier, cfg)
	srv := &http.Server{
		Addr: addr, Handler: gw.Handler(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
	}

	// Other services are not readiness checks: one of them being down should fail its
	// own endpoints, not take the whole API off the load balancer.
	health.Ready(nil)
	slog.Info("serving HTTP", "addr", addr)
	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), app.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(stopCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
