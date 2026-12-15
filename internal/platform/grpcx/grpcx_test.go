package grpcx_test

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	productv1 "github.com/quangnhut/goshop/gen/goshop/product/v1"
	"github.com/quangnhut/goshop/internal/platform/auth"
	"github.com/quangnhut/goshop/internal/platform/grpcx"
)

type products struct {
	productv1.UnimplementedProductServiceServer
}

func (products) ListCategories(context.Context, *productv1.ListCategoriesRequest) (*productv1.ListCategoriesResponse, error) {
	return &productv1.ListCategoriesResponse{}, nil
}

// TestClientFollowsDNS replaces the only server and its DNS record, like a rolling update
// does. The client has to find the new one quickly.
func TestClientFollowsDNS(t *testing.T) {
	internal, err := auth.NewInternal(strings.Repeat("s", 32), "test")
	if err != nil {
		t.Fatal(err)
	}
	start := func(addr string) (*grpc.Server, string) {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Skipf("cannot listen on %s: %v", addr, err) // macOS has only 127.0.0.1
		}
		srv := grpcx.NewServer(internal)
		productv1.RegisterProductServiceServer(srv, products{})
		go func() { _ = srv.Serve(ln) }()
		t.Cleanup(srv.Stop)
		return srv, ln.Addr().String()
	}
	old, addr := start("127.0.0.1:0")
	_, port, _ := net.SplitHostPort(addr)
	var current atomic.Value
	current.Store("127.0.0.1")
	dnsAddr := fakeDNS(t, &current)

	conn, err := grpcx.Dial("dns://"+dnsAddr+"/product.test.:"+port, internal)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	client := productv1.NewProductServiceClient(conn)
	if _, err := client.ListCategories(context.Background(), &productv1.ListCategoriesRequest{}); err != nil {
		t.Fatal(err)
	}

	start("127.0.0.2:" + port)
	current.Store("127.0.0.2")
	old.Stop()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		_, err := client.ListCategories(context.Background(), &productv1.ListCategoriesRequest{})
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the client still uses the old address: %v", err)
		}
	}
}
