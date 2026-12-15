package gateway_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	orderv1 "github.com/quangnhut/goshop/gen/goshop/order/v1"
	productv1 "github.com/quangnhut/goshop/gen/goshop/product/v1"
	userv1 "github.com/quangnhut/goshop/gen/goshop/user/v1"
	"github.com/quangnhut/goshop/internal/gateway"
	"github.com/quangnhut/goshop/internal/platform/auth"
	"github.com/quangnhut/goshop/internal/product"
	"github.com/quangnhut/goshop/internal/testutil"
)

const id = "0192d3a0-0000-7000-8000-000000000001"

// The fakes embed the client interface: a call that a test does not expect panics.
type fakeUsers struct{ userv1.UserServiceClient }

func (fakeUsers) Login(context.Context, *userv1.LoginRequest, ...grpc.CallOption) (*userv1.TokenPair, error) {
	return &userv1.TokenPair{AccessToken: "a", RefreshToken: "r", ExpiresInSeconds: 900}, nil
}

type fakeProducts struct {
	productv1.ProductServiceClient
	err  error
	list *productv1.ListProductsRequest
}

func (f *fakeProducts) GetProduct(context.Context, *productv1.GetProductRequest, ...grpc.CallOption) (*productv1.Product, error) {
	return &productv1.Product{Id: id, Name: "Thing"}, f.err
}

func (f *fakeProducts) ListProducts(_ context.Context, r *productv1.ListProductsRequest, _ ...grpc.CallOption) (*productv1.ListProductsResponse, error) {
	f.list = r
	return &productv1.ListProductsResponse{}, nil
}

func (f *fakeProducts) CreateProduct(_ context.Context, r *productv1.CreateProductRequest, _ ...grpc.CallOption) (*productv1.Product, error) {
	return &productv1.Product{Id: id, Name: r.GetName(), Price: r.GetPrice(), Stock: r.GetStock()}, nil
}

type fakeOrders struct {
	orderv1.OrderServiceClient
	err    error
	create *orderv1.CreateOrderRequest
	get    *orderv1.GetOrderRequest
	export []*orderv1.Order
}

func (f *fakeOrders) CreateOrder(_ context.Context, r *orderv1.CreateOrderRequest, _ ...grpc.CallOption) (*orderv1.Order, error) {
	f.create = r
	return &orderv1.Order{Id: id, Status: "placed"}, f.err
}

func (f *fakeOrders) GetOrder(_ context.Context, r *orderv1.GetOrderRequest, _ ...grpc.CallOption) (*orderv1.Order, error) {
	f.get = r
	return &orderv1.Order{Id: id}, nil
}

func (f *fakeOrders) ExportOrders(context.Context, *orderv1.ExportOrdersRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[orderv1.Order], error) {
	return &fakeStream{orders: f.export, err: f.err}, nil
}

type fakeStream struct {
	grpc.ClientStream
	orders []*orderv1.Order
	err    error
}

func (s *fakeStream) Recv() (*orderv1.Order, error) {
	if len(s.orders) == 0 {
		if s.err != nil {
			return nil, s.err
		}
		return nil, io.EOF
	}
	o := s.orders[0]
	s.orders = s.orders[1:]
	return o, nil
}

type env struct {
	t        *testing.T
	handler  http.Handler
	issuer   *auth.Issuer
	products *fakeProducts
	orders   *fakeOrders
}

func setup(t *testing.T) *env {
	t.Helper()
	priv, pub := testutil.Keys(t)
	issuer, err := auth.NewIssuer(priv, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := auth.NewVerifier(pub)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, issuer: issuer, products: &fakeProducts{}, orders: &fakeOrders{}}
	e.handler = gateway.New(fakeUsers{}, e.products, e.orders, verifier, gateway.Config{
		AllowedOrigins: []string{"https://shop.example"}, TrustedProxies: 1, AuthPerMinute: 3,
	}).Handler()
	return e
}

func (e *env) token(role string) string {
	tok, err := e.issuer.Issue(auth.Identity{UserID: "user-1", Role: role})
	if err != nil {
		e.t.Fatal(err)
	}
	return "Bearer " + tok
}

func (e *env) do(method, path, body string, headers ...string) (*httptest.ResponseRecorder, gateway.ErrorBody) {
	e.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	var out gateway.ErrorResponse
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out.Error
}

func TestAccessControl(t *testing.T) {
	e := setup(t)
	body := `{"category_id":"` + id + `","name":"Thing","price":0,"stock":3}`
	tests := map[string]struct {
		method, path, auth string
		want               int
	}{
		"public":                       {"GET", "/api/v1/products/" + id, "", 200},
		"anonymous admin route":        {"POST", "/api/v1/products", "", 401},
		"forged token":                 {"POST", "/api/v1/products", "Bearer nope", 401},
		"customer on admin route":      {"POST", "/api/v1/products", e.token(auth.RoleCustomer), 403},
		"customer on the export":       {"GET", "/api/v1/admin/orders/export", e.token(auth.RoleCustomer), 403},
		"admin":                        {"POST", "/api/v1/products", e.token(auth.RoleAdmin), 201},
		"anonymous order":              {"GET", "/api/v1/orders/" + id, "", 401},
		"unknown route":                {"GET", "/nope", "", 404},
		"metrics are not on this port": {"GET", "/metrics", "", 404},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			w, _ := e.do(tt.method, tt.path, body, "Authorization", tt.auth)
			if w.Code != tt.want {
				t.Errorf("status = %d, want %d: %s", w.Code, tt.want, w.Body)
			}
		})
	}
}

func TestCustomersOnlySeeTheirOrders(t *testing.T) {
	e := setup(t)
	e.do("GET", "/api/v1/orders/"+id, "", "Authorization", e.token(auth.RoleCustomer))
	if e.orders.get.GetUserId() != "user-1" {
		t.Error("a customer's request is not limited to their own orders")
	}
	e.do("GET", "/api/v1/orders/"+id, "", "Authorization", e.token(auth.RoleAdmin))
	if e.orders.get.UserId != nil {
		t.Error("an admin should see every order")
	}
}

func TestValidation(t *testing.T) {
	e := setup(t)
	tests := map[string]struct{ body, field string }{
		"no items":       {`{"items":[]}`, "items"},
		"bad product ID": {`{"items":[{"product_id":"x","quantity":1}]}`, "items[0].product_id"},
		"zero quantity":  {`{"items":[{"product_id":"` + id + `","quantity":0}]}`, "items[0].quantity"},
		"unknown field":  {`{"items":[],"total":1}`, ""},
		"wrong type":     {`{"items":"x"}`, ""},
		"not JSON":       {`{`, ""},
		"empty":          {``, ""},
		"two objects":    {`{"items":[{"product_id":"` + id + `","quantity":1}]}{}`, ""},
		"too large":      {`{"items":"` + strings.Repeat("x", 2<<20) + `"}`, ""},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			w, body := e.do("POST", "/api/v1/orders", tt.body, "Authorization", e.token(auth.RoleCustomer))
			if w.Code != 400 || body.Code != "INVALID_ARGUMENT" || body.RequestID == "" {
				t.Fatalf("got %d %s", w.Code, w.Body)
			}
			if _, ok := body.Fields[tt.field]; tt.field != "" && !ok {
				t.Errorf("fields = %v, want %q", body.Fields, tt.field)
			}
			if strings.Contains(body.Message, "gateway.") {
				t.Errorf("message leaks Go types: %s", body.Message)
			}
		})
	}
	for _, path := range []string{"/products?page=0", "/products?limit=101", "/products?min_price=x", "/products/not-a-uuid"} {
		if w, _ := e.do("GET", "/api/v1"+path, ""); w.Code != 400 {
			t.Errorf("GET %s = %d", path, w.Code)
		}
	}
}

func TestListProducts(t *testing.T) {
	e := setup(t)
	w, _ := e.do("GET", "/api/v1/products?category=keyboards&min_price=0&page=2&limit=5", "")
	if !strings.Contains(w.Body.String(), `"data":[]`) {
		t.Errorf("an empty list must be [], got %s", w.Body)
	}
	r := e.products.list
	if r.GetCategory() != "keyboards" || r.MinPrice == nil || r.MaxPrice != nil || r.GetPage() != 2 || r.GetLimit() != 5 {
		t.Errorf("request = %v", r)
	}
}

func TestCreateOrder(t *testing.T) {
	e := setup(t)
	body := `{"items":[{"product_id":"` + id + `","quantity":2}]}`
	w, _ := e.do("POST", "/api/v1/orders", body, "Authorization", e.token(auth.RoleCustomer), "Idempotency-Key", "k1")
	if w.Code != 201 || e.orders.create.GetIdempotencyKey() != "k1" || e.orders.create.GetUserId() != "user-1" {
		t.Errorf("got %d, request %v", w.Code, e.orders.create)
	}
	e.do("POST", "/api/v1/orders", body, "Authorization", e.token(auth.RoleCustomer))
	if uuid.Validate(e.orders.create.GetIdempotencyKey()) != nil {
		t.Error("no key was generated")
	}
	e.orders.err = product.ErrInsufficientStock
	if w, body := e.do("POST", "/api/v1/orders", body, "Authorization", e.token(auth.RoleCustomer)); w.Code != 409 || body.Code != "INSUFFICIENT_STOCK" {
		t.Errorf("insufficient stock: %d %s", w.Code, w.Body)
	}
}

func TestErrorsHideInternals(t *testing.T) {
	e := setup(t)
	for code, want := range map[codes.Code]int{
		codes.Internal: 500, codes.Unavailable: 503, codes.DeadlineExceeded: 504,
		// A service rejecting the gateway's own token is our bug, not the client's.
		codes.Unauthenticated: 500,
	} {
		e.products.err = status.Error(code, "secret host 10.0.0.7")
		w, _ := e.do("GET", "/api/v1/products/"+id, "")
		if w.Code != want || strings.Contains(w.Body.String(), "10.0.0.7") {
			t.Errorf("%v: %d %s", code, w.Code, w.Body)
		}
	}
}

func TestRateLimitPerClient(t *testing.T) {
	e := setup(t)
	login := func(xff string) int {
		w, _ := e.do("POST", "/api/v1/auth/login", `{"email":"a@example.com","password":"password1"}`, "X-Forwarded-For", xff)
		return w.Code
	}
	for range 3 {
		if got := login("1.1.1.1"); got != 200 {
			t.Fatalf("login = %d", got)
		}
	}
	if got := login("1.1.1.1"); got != 429 {
		t.Errorf("fourth login = %d", got)
	}
	if got := login("9.9.9.9, 1.1.1.1"); got != 429 {
		t.Errorf("a forged X-Forwarded-For entry bypassed the limit: %d", got)
	}
	if got := login("2.2.2.2"); got != 200 {
		t.Errorf("another client = %d", got)
	}
}

func TestCORS(t *testing.T) {
	e := setup(t)
	for origin, allowed := range map[string]bool{"https://shop.example": true, "https://evil.example": false} {
		w, _ := e.do("OPTIONS", "/api/v1/orders", "", "Origin", origin, "Access-Control-Request-Method", "POST")
		if got := w.Header().Get("Access-Control-Allow-Origin") == origin; got != allowed {
			t.Errorf("%s: allowed = %v", origin, got)
		}
	}
}

func TestExport(t *testing.T) {
	e := setup(t)
	server := httptest.NewServer(e.handler)
	defer server.Close()
	get := func() (int, string, error) {
		r, _ := http.NewRequest(http.MethodGet, server.URL+"/api/v1/admin/orders/export", nil)
		r.Header.Set("Authorization", e.token(auth.RoleAdmin))
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			return 0, "", err
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), err
	}
	two := []*orderv1.Order{{Id: "o1", Total: 5}, {Id: "o2"}}
	e.orders.export = two
	if code, body, err := get(); err != nil || code != 200 || strings.Count(body, "\n") != 3 {
		t.Errorf("export = %d %q %v", code, body, err)
	}
	e.orders.err = status.Error(codes.Unavailable, "down")
	e.orders.export = nil
	if code, _, _ := get(); code != 503 {
		t.Errorf("failure before the first row = %d", code)
	}
	e.orders.export = two
	if _, _, err := get(); err == nil {
		t.Error("a truncated export must not look complete")
	}
}

func TestOpenAPIDocument(t *testing.T) {
	e := setup(t)
	if w, _ := e.do("GET", "/swagger/doc.json", ""); w.Code != 200 || !json.Valid(w.Body.Bytes()) {
		t.Errorf("doc.json = %d", w.Code)
	}
}
