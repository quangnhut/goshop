// Package grpcx builds gRPC servers and clients with the same authentication,
// metrics, tracing, timeouts and retries everywhere.
package grpcx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime/debug"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/resolver/dns"
	"google.golang.org/grpc/status"

	"github.com/quangnhut/goshop/internal/platform/app"
	"github.com/quangnhut/goshop/internal/platform/apperr"
	"github.com/quangnhut/goshop/internal/platform/auth"
)

const authHeader = "authorization"

var rpcDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "goshop_rpc_duration_seconds",
	Help:    "Duration of gRPC calls handled by this service.",
	Buckets: prometheus.DefBuckets,
}, []string{"method", "code"})

// NewServer returns a server that only accepts calls from other GoShop services.
func NewServer(internal *auth.Internal) *grpc.Server {
	handle := func(ctx context.Context, method string, call func() error) (err error) {
		start := time.Now()
		defer func() {
			if p := recover(); p != nil {
				slog.ErrorContext(ctx, "panic", "method", method, "panic", p, "stack", string(debug.Stack()))
				err = status.Error(codes.Internal, "internal error")
			}
			rpcDuration.WithLabelValues(method, status.Code(err).String()).Observe(time.Since(start).Seconds())
		}()
		if err := authenticate(ctx, internal); err != nil {
			return err
		}
		cause := call()
		wire := apperr.ToGRPC(cause)
		switch status.Code(wire) {
		case codes.Internal, codes.Unknown, codes.Unavailable, codes.DeadlineExceeded:
			slog.ErrorContext(ctx, "rpc failed", "method", method, "error", cause)
		}
		return wire
	}
	return grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			// Recycling connections makes clients look up DNS again, which is how
			// they discover pods added by the autoscaler.
			MaxConnectionAge:      time.Minute,
			MaxConnectionAgeGrace: 30 * time.Second,
		}),
		grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (resp any, err error) {
			err = handle(ctx, info.FullMethod, func() (err error) { resp, err = next(ctx, req); return err })
			return resp, err
		}),
		grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, next grpc.StreamHandler) error {
			return handle(ss.Context(), info.FullMethod, func() error { return next(srv, ss) })
		}),
	)
}

func authenticate(ctx context.Context, internal *auth.Internal) error {
	md, _ := metadata.FromIncomingContext(ctx)
	for _, h := range md.Get(authHeader) {
		if token, ok := strings.CutPrefix(h, "Bearer "); ok {
			if _, err := internal.Verify(token); err == nil {
				return nil
			}
		}
	}
	return status.Error(codes.Unauthenticated, "missing or invalid service token")
}

// Serve runs srv until ctx is cancelled, then lets running calls finish.
func Serve(ctx context.Context, srv *grpc.Server, addr string) error {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	slog.Info("serving gRPC", "addr", addr)
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	force := time.AfterFunc(app.ShutdownTimeout, srv.Stop)
	defer force.Stop()
	srv.GracefulStop()
	return nil
}

// grpc-go waits 30 seconds between DNS lookups by default. A rolling update can replace
// every pod in less time than that, leaving clients with only dead addresses.
func init() { dns.SetMinResolutionInterval(time.Second) }

// serviceConfig balances over every pod behind a headless Service. Calls are
// retried when a pod goes away, but only those that are safe to repeat: Register, Refresh
// and the catalog writes are left out on purpose.
const serviceConfig = `{
  "loadBalancingConfig": [{"round_robin": {}}],
  "methodConfig": [{
    "name": [
      {"service": "goshop.user.v1.UserService", "method": "GetUser"},
      {"service": "goshop.user.v1.UserService", "method": "Login"},
      {"service": "goshop.user.v1.UserService", "method": "Logout"},
      {"service": "goshop.product.v1.ProductService", "method": "ListCategories"},
      {"service": "goshop.product.v1.ProductService", "method": "GetCategory"},
      {"service": "goshop.product.v1.ProductService", "method": "ListProducts"},
      {"service": "goshop.product.v1.ProductService", "method": "GetProduct"},
      {"service": "goshop.product.v1.ProductService", "method": "ReserveStock"},
      {"service": "goshop.product.v1.ProductService", "method": "ReleaseStock"},
      {"service": "goshop.order.v1.OrderService"}
    ],
    "retryPolicy": {
      "maxAttempts": 4,
      "initialBackoff": "0.1s",
      "maxBackoff": "1s",
      "backoffMultiplier": 2,
      "retryableStatusCodes": ["UNAVAILABLE"]
    }
  }]
}`

// Dial returns a client connection to target. It connects lazily, so services can
// start in any order.
func Dial(target string, internal *auth.Internal) (*grpc.ClientConn, error) {
	return grpc.NewClient(target,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(internalCreds{internal}),
		grpc.WithDefaultServiceConfig(serviceConfig),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			return apperr.FromGRPC(invoke(ctx, method, req, reply, cc, opts...))
		}),
	)
}

type internalCreds struct{ internal *auth.Internal }

func (c internalCreds) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	token, err := c.internal.Issue()
	if err != nil {
		return nil, errors.New("sign service token")
	}
	return map[string]string{authHeader: "Bearer " + token}, nil
}

// RequireTransportSecurity is false because traffic stays on the cluster network. See
// "Trade-offs" in docs/architecture.md.
func (internalCreds) RequireTransportSecurity() bool { return false }
