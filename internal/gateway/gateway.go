// Package gateway is the public REST API. It validates input, authenticates users and
// translates HTTP to gRPC. It holds no state and no business rules.
package gateway

import (
	"context"
	"net/http"
	"time"

	httpSwagger "github.com/swaggo/http-swagger/v2"

	orderv1 "github.com/quangnhut/goshop/gen/goshop/order/v1"
	productv1 "github.com/quangnhut/goshop/gen/goshop/product/v1"
	userv1 "github.com/quangnhut/goshop/gen/goshop/user/v1"
	_ "github.com/quangnhut/goshop/internal/gateway/docs" // registers the OpenAPI document
	"github.com/quangnhut/goshop/internal/platform/auth"
)

const requestTimeout = 10 * time.Second

// Config tunes the gateway.
type Config struct {
	AllowedOrigins []string // for CORS; "*" allows any
	TrustedProxies int      // reverse proxies in front that append to X-Forwarded-For
	AuthPerMinute  int      // login, register and refresh calls allowed per client IP
}

// Gateway serves the REST API.
type Gateway struct {
	users    userv1.UserServiceClient
	products productv1.ProductServiceClient
	orders   orderv1.OrderServiceClient
	verifier *auth.Verifier
	limiter  *ipLimiter
	cfg      Config
}

// New returns a Gateway.
func New(u userv1.UserServiceClient, p productv1.ProductServiceClient, o orderv1.OrderServiceClient, v *auth.Verifier, cfg Config) *Gateway {
	return &Gateway{users: u, products: p, orders: o, verifier: v, limiter: newIPLimiter(cfg.AuthPerMinute), cfg: cfg}
}

// handlerFunc is a handler whose error is turned into a JSON response in one place.
type handlerFunc func(w http.ResponseWriter, r *http.Request) error

// Handler returns the complete HTTP handler.
//
//	@title						GoShop API
//	@version					1.0
//	@description				E-commerce backend. Prices are integers in the smallest currency unit.
//	@BasePath					/api/v1
//	@securityDefinitions.apikey	Bearer
//	@in							header
//	@name						Authorization
//	@description				"Bearer " followed by an access token
func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	public := func(pattern string, h handlerFunc) { mux.Handle(pattern, g.route(pattern, withTimeout(h))) }
	limited := func(pattern string, h handlerFunc) { public(pattern, g.rateLimit(h)) }
	user := func(pattern string, h handlerFunc) { public(pattern, g.requireUser(h)) }
	admin := func(pattern string, h handlerFunc) { public(pattern, g.requireAdmin(h)) }

	limited("POST /api/v1/auth/register", g.register)
	limited("POST /api/v1/auth/login", g.login)
	limited("POST /api/v1/auth/refresh", g.refresh)
	public("POST /api/v1/auth/logout", g.logout)
	user("GET /api/v1/me", g.getProfile)
	user("PATCH /api/v1/me", g.updateProfile)

	public("GET /api/v1/categories", g.listCategories)
	public("GET /api/v1/categories/{id}", g.getCategory)
	admin("POST /api/v1/categories", g.createCategory)
	admin("PUT /api/v1/categories/{id}", g.updateCategory)
	admin("DELETE /api/v1/categories/{id}", g.deleteCategory)

	public("GET /api/v1/products", g.listProducts)
	public("GET /api/v1/products/{id}", g.getProduct)
	admin("POST /api/v1/products", g.createProduct)
	admin("PUT /api/v1/products/{id}", g.updateProduct)
	admin("DELETE /api/v1/products/{id}", g.deleteProduct)
	admin("POST /api/v1/products/{id}/stock", g.adjustStock)

	user("POST /api/v1/orders", g.createOrder)
	user("GET /api/v1/orders", g.listOrders)
	user("GET /api/v1/orders/{id}", g.getOrder)
	user("POST /api/v1/orders/{id}/cancel", g.cancelOrder)
	// The export streams for as long as it needs, so it gets no timeout.
	const export = "GET /api/v1/admin/orders/export"
	mux.Handle(export, g.route(export, g.requireAdmin(g.exportOrders)))

	mux.Handle("GET /swagger/", httpSwagger.Handler())
	mux.Handle("/", g.route("unmatched", func(http.ResponseWriter, *http.Request) error { return errRouteNotFound }))
	return g.cors(mux)
}

func withTimeout(h handlerFunc) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
		defer cancel()
		return h(w, r.WithContext(ctx))
	}
}
