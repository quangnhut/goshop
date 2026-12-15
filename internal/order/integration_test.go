package order_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	productv1 "github.com/quangnhut/goshop/gen/goshop/product/v1"
	"github.com/quangnhut/goshop/internal/order"
	orderdb "github.com/quangnhut/goshop/internal/order/db"
	"github.com/quangnhut/goshop/internal/platform/auth"
	"github.com/quangnhut/goshop/internal/platform/events"
	"github.com/quangnhut/goshop/internal/platform/grpcx"
	"github.com/quangnhut/goshop/internal/product"
	productdb "github.com/quangnhut/goshop/internal/product/db"
	"github.com/quangnhut/goshop/internal/testutil"
)

// TestCheckout runs the order service against a real product service over gRPC, each with
// its own database.
func TestCheckout(t *testing.T) {
	rdb := testutil.Redis(t, 2)
	products := product.NewService(product.NewRepository(testutil.Postgres(t, product.Migrations())), product.NewRedisCache(rdb, time.Minute))
	internal, err := auth.NewInternal(strings.Repeat("s", 32), "test")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpcx.NewServer(internal)
	productv1.RegisterProductServiceServer(srv, product.NewServer(products))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	conn, err := grpcx.Dial(ln.Addr().String(), internal)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	repo := order.NewRepository(testutil.Postgres(t, order.Migrations()))
	svc := order.NewService(repo, order.NewRemoteCatalog(productv1.NewProductServiceClient(conn)))

	category, err := products.CreateCategory(ctx, productdb.CreateCategoryParams{ID: uuid.New(), Name: "C", Slug: "c"})
	if err != nil {
		t.Fatal(err)
	}
	add := func(stock int32) productdb.Product {
		t.Helper()
		p, err := products.CreateProduct(ctx, productdb.CreateProductParams{ID: uuid.New(), CategoryID: &category.ID, Name: "Thing", Price: 500, Stock: stock})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	stock := func(id uuid.UUID) int32 {
		t.Helper()
		p, err := products.Product(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return p.Stock
	}

	t.Run("two buyers, one item", func(t *testing.T) {
		last := add(1)
		var won, lost atomic.Int32
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				_, err := svc.Create(ctx, uuid.New(), "k", []order.Item{{ProductID: last.ID, Quantity: 1}})
				switch {
				case err == nil:
					won.Add(1)
				case errors.Is(err, product.ErrInsufficientStock): // survives the gRPC round trip
					lost.Add(1)
				default:
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if won.Load() != 1 || lost.Load() != 1 {
			t.Errorf("%d orders succeeded and %d were refused", won.Load(), lost.Load())
		}
	})

	t.Run("simultaneous retries place one order", func(t *testing.T) {
		p := add(10)
		user := uuid.New()
		ids := make([]uuid.UUID, 8)
		var wg sync.WaitGroup
		for i := range ids {
			wg.Go(func() {
				o, err := svc.Create(ctx, user, "same-key", []order.Item{{ProductID: p.ID, Quantity: 1}})
				if err != nil {
					t.Error(err)
				}
				ids[i] = o.ID
			})
		}
		wg.Wait()
		for _, id := range ids {
			if id != ids[0] {
				t.Fatalf("got different orders: %v", ids)
			}
		}
		if got := stock(p.ID); got != 9 {
			t.Errorf("stock = %d, want 9", got)
		}
		o, err := svc.Cancel(ctx, ids[0], &user)
		if err != nil || o.Status != order.Cancelled || stock(p.ID) != 10 {
			t.Errorf("cancel = %s, %v, stock %d", o.Status, err, stock(p.ID))
		}
	})

	t.Run("client disconnects", func(t *testing.T) {
		p := add(1)
		gone, cancel := context.WithCancel(ctx)
		cancel()
		if o, err := svc.Create(gone, uuid.New(), "k", []order.Item{{ProductID: p.ID, Quantity: 1}}); err != nil || o.Status != order.Placed {
			t.Errorf("order = %s, %v", o.Status, err)
		}
	})

	t.Run("list and export", func(t *testing.T) {
		p := add(10)
		user := uuid.New()
		for _, key := range []string{"1", "2", "3"} {
			if _, err := svc.Create(ctx, user, key, []order.Item{{ProductID: p.ID, Quantity: 2}}); err != nil {
				t.Fatal(err)
			}
		}
		page, total, err := svc.List(ctx, &user, 2, 0)
		if err != nil || total != 3 || len(page) != 2 || page[0].Total != 1000 || page[0].Items[0].Name != "Thing" {
			t.Errorf("List = %+v, %d, %v", page, total, err)
		}
		_, all, err := svc.List(ctx, nil, 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		var exported int64
		if err := svc.Export(ctx, func(order.Order) error { exported++; return nil }); err != nil || exported != all {
			t.Errorf("exported %d of %d, %v", exported, all, err)
		}
	})

	t.Run("lost events are sent again once", func(t *testing.T) {
		p := add(1)
		o, err := svc.Create(ctx, uuid.New(), "k", []order.Item{{ProductID: p.ID, Quantity: 1}})
		if err != nil {
			t.Fatal(err)
		}
		// Everything leaves the outbox, and then Redis loses it.
		if _, err := repo.DrainOutbox(ctx, 1000, func([]orderdb.Outbox) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if n, err := repo.ResendUnconfirmed(ctx, time.Now().Add(-time.Minute), 1000); n != 0 || err != nil {
			t.Errorf("recent orders were resent: %d, %v", n, err)
		}
		if n, err := repo.ResendUnconfirmed(ctx, time.Now().Add(time.Minute), 1000); n == 0 || err != nil {
			t.Errorf("resent %d, %v", n, err)
		}
		if n, err := repo.ResendUnconfirmed(ctx, time.Now().Add(time.Minute), 1000); n != 0 || err != nil {
			t.Errorf("resent twice: %d, %v", n, err)
		}
		found := false
		if _, err := repo.DrainOutbox(ctx, 1000, func(rows []orderdb.Outbox) error {
			for _, row := range rows {
				var ev events.OrderCreated
				if err := json.Unmarshal(row.Payload, &ev); err != nil {
					return err
				}
				found = found || ev == events.OrderCreated{OrderID: o.ID.String(), UserID: o.UserID.String()}
			}
			return errors.New("keep them for the next test")
		}); err == nil || !found {
			t.Errorf("event found: %v, %v", found, err)
		}
	})

	t.Run("outbox", func(t *testing.T) {
		boom := errors.New("redis is down")
		var before int
		_, err := repo.DrainOutbox(ctx, 1000, func(rows []orderdb.Outbox) error { before = len(rows); return boom })
		if !errors.Is(err, boom) || before == 0 {
			t.Fatalf("failed publish = %v with %d events", err, before)
		}
		// The failure lost nothing: the relay now delivers every event.
		relayCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { _ = order.RunRelay(relayCtx, repo, rdb); close(done) }()
		deadline := time.Now().Add(5 * time.Second)
		for rdb.XLen(ctx, events.OrdersStream).Val() < int64(before) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		cancel()
		<-done
		msgs := rdb.XRange(ctx, events.OrdersStream, "-", "+").Val()
		if len(msgs) != before {
			t.Fatalf("published %d of %d events", len(msgs), before)
		}
		var ev events.OrderCreated
		if err := json.Unmarshal([]byte(msgs[0].Values[events.FieldPayload].(string)), &ev); err != nil || ev.OrderID == "" {
			t.Errorf("payload = %+v, %v", ev, err)
		}
	})
}

func TestServerRejectsCallsWithoutServiceToken(t *testing.T) {
	good, _ := auth.NewInternal(strings.Repeat("a", 32), "product")
	bad, _ := auth.NewInternal(strings.Repeat("b", 32), "intruder")
	srv := grpcx.NewServer(good)
	productv1.RegisterProductServiceServer(srv, productv1.UnimplementedProductServiceServer{})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	for name, tt := range map[string]struct {
		caller *auth.Internal
		want   string
	}{"trusted": {good, "Unimplemented"}, "intruder": {bad, "Unauthenticated"}} {
		conn, err := grpcx.Dial(ln.Addr().String(), tt.caller)
		if err != nil {
			t.Fatal(err)
		}
		_, err = productv1.NewProductServiceClient(conn).ListCategories(ctx, &productv1.ListCategoriesRequest{})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %s", name, err, tt.want)
		}
		_ = conn.Close()
	}
}
