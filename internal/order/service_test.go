package order_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/quangnhut/goshop/internal/order"
	"github.com/quangnhut/goshop/internal/order/db"
	"github.com/quangnhut/goshop/internal/platform/events"
	"github.com/quangnhut/goshop/internal/product"
)

// fakeStore keeps orders in memory.
type fakeStore struct {
	orders map[uuid.UUID]*order.Order
	events []events.OrderCreated
}

func (f *fakeStore) Create(_ context.Context, p db.InsertOrderParams, items []order.Item) (order.Order, error) {
	for _, o := range f.orders {
		if o.UserID == p.UserID && o.IdempotencyKey == p.IdempotencyKey {
			return *o, nil
		}
	}
	o := &order.Order{Order: db.Order{
		ID: p.ID, UserID: p.UserID, IdempotencyKey: p.IdempotencyKey, RequestHash: p.RequestHash,
		Status: order.Pending, UpdatedAt: time.Now(),
	}}
	for _, it := range items {
		o.Items = append(o.Items, db.OrderItem{OrderID: p.ID, ProductID: it.ProductID, Quantity: it.Quantity})
	}
	f.orders[p.ID] = o
	return *o, nil
}

func (f *fakeStore) Order(_ context.Context, id uuid.UUID) (order.Order, error) {
	if o, ok := f.orders[id]; ok {
		return *o, nil
	}
	return order.Order{}, order.ErrNotFound
}

func (f *fakeStore) Orders(context.Context, *uuid.UUID, int32, int32) ([]order.Order, int64, error) {
	return nil, 0, nil
}

func (f *fakeStore) OrdersAfter(context.Context, uuid.UUID, int32) ([]order.Order, error) {
	return nil, nil
}

func (f *fakeStore) Stale(_ context.Context, olderThan time.Time, _ int32) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	for _, o := range f.orders {
		if (o.Status == order.Pending || o.Status == order.Cancelling) && o.UpdatedAt.Before(olderThan) {
			ids = append(ids, o.ID)
		}
	}
	return ids, nil
}

func (f *fakeStore) ResendUnconfirmed(context.Context, time.Time, int32) (int64, error) {
	return 0, nil // see TestCheckout for the real one
}

func (f *fakeStore) Place(_ context.Context, id uuid.UUID, total int64, lines []order.Snapshot, ev events.OrderCreated) (bool, error) {
	o := f.orders[id]
	if o.Status != order.Pending {
		return false, nil
	}
	o.Status, o.Total = order.Placed, total
	for i := range o.Items {
		o.Items[i].Name, o.Items[i].UnitPrice = lines[i].Name, lines[i].UnitPrice
	}
	f.events = append(f.events, ev)
	return true, nil
}

func (f *fakeStore) Transition(_ context.Context, id uuid.UUID, to, reason string, from ...string) (bool, error) {
	o, ok := f.orders[id]
	if !ok || !slices.Contains(from, o.Status) {
		return false, nil
	}
	o.Status, o.RejectReason = to, reason
	return true, nil
}

// fakeCatalog sells everything for 100 unless it is told to fail.
type fakeCatalog struct {
	err      error
	reserved map[uuid.UUID]bool
	onCall   func()
}

func (f *fakeCatalog) Reserve(_ context.Context, id uuid.UUID, items []order.Item) ([]order.Snapshot, error) {
	if f.onCall != nil {
		f.onCall()
	}
	if f.err != nil {
		return nil, f.err
	}
	f.reserved[id] = true
	var out []order.Snapshot
	for _, it := range items {
		out = append(out, order.Snapshot{ProductID: it.ProductID, Name: "thing", UnitPrice: 100, Quantity: it.Quantity})
	}
	return out, nil
}

func (f *fakeCatalog) Release(_ context.Context, id uuid.UUID) error {
	if f.err != nil {
		return f.err
	}
	delete(f.reserved, id)
	return nil
}

func setup() (*order.Service, *fakeStore, *fakeCatalog) {
	s := &fakeStore{orders: map[uuid.UUID]*order.Order{}}
	c := &fakeCatalog{reserved: map[uuid.UUID]bool{}}
	return order.NewService(s, c), s, c
}

var (
	ctx         = context.Background()
	errDown     = status.Error(codes.Unavailable, "product-service is down")
	productA    = uuid.MustParse("00000000-0000-0000-0000-00000000000a")
	productB    = uuid.MustParse("00000000-0000-0000-0000-00000000000b")
	basket      = []order.Item{{ProductID: productB, Quantity: 1}, {ProductID: productA, Quantity: 2}}
	sameBasket  = []order.Item{{ProductID: productA, Quantity: 1}, {ProductID: productB, Quantity: 1}, {ProductID: productA, Quantity: 1}}
	otherBasket = []order.Item{{ProductID: productA, Quantity: 9}}
)

func TestCreateIsIdempotent(t *testing.T) {
	svc, store, _ := setup()
	user := uuid.New()
	first, err := svc.Create(ctx, user, "key", basket)
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != order.Placed || first.Total != 300 {
		t.Errorf("order = %s, total %d", first.Status, first.Total)
	}
	// The same basket written differently is still the same request.
	again, err := svc.Create(ctx, user, "key", sameBasket)
	if err != nil || again.ID != first.ID {
		t.Errorf("replay = %v, %v", again.ID, err)
	}
	if len(store.events) != 1 {
		t.Errorf("%d events published, want 1", len(store.events))
	}
	if _, err := svc.Create(ctx, user, "key", otherBasket); !errors.Is(err, order.ErrKeyReused) {
		t.Errorf("same key, other basket: %v", err)
	}
	if other, err := svc.Create(ctx, uuid.New(), "key", basket); err != nil || other.ID == first.ID {
		t.Errorf("keys must be scoped to the user: %v", err)
	}
}

func TestCreateValidates(t *testing.T) {
	svc, store, _ := setup()
	for name, c := range map[string]struct {
		key   string
		items []order.Item
	}{
		"no items":      {"k", nil},
		"zero quantity": {"k", []order.Item{{ProductID: productA}}},
		"no key":        {"", basket},
	} {
		if _, err := svc.Create(ctx, uuid.New(), c.key, c.items); status.Code(err) == codes.OK {
			t.Errorf("%s was accepted", name)
		}
	}
	if len(store.orders) != 0 {
		t.Error("an invalid order was stored")
	}
}

func TestRejectedOrderStaysRejected(t *testing.T) {
	for _, reason := range []error{product.ErrInsufficientStock, product.ErrNotFound} {
		svc, store, catalog := setup()
		user := uuid.New()
		catalog.err = reason
		if _, err := svc.Create(ctx, user, "key", basket); !errors.Is(err, reason) {
			t.Fatalf("err = %v, want %v", err, reason)
		}
		catalog.err = nil // even after restocking, the key keeps its first answer
		if _, err := svc.Create(ctx, user, "key", basket); !errors.Is(err, reason) {
			t.Errorf("replay = %v, want %v", err, reason)
		}
		if len(store.events) != 0 {
			t.Error("a rejected order published an event")
		}
	}
}

func TestRetryResumesInterruptedOrder(t *testing.T) {
	svc, store, catalog := setup()
	user := uuid.New()
	catalog.err = errDown
	if _, err := svc.Create(ctx, user, "key", basket); !errors.Is(err, errDown) {
		t.Fatalf("err = %v", err)
	}
	catalog.err = nil
	o, err := svc.Create(ctx, user, "key", basket)
	if err != nil || o.Status != order.Placed || len(store.orders) != 1 {
		t.Errorf("resumed order = %+v, %v", o.Status, err)
	}
}

func TestOrderCancelledDuringCheckout(t *testing.T) {
	svc, store, catalog := setup()
	catalog.onCall = func() { // Reconcile wins the race
		for _, o := range store.orders {
			o.Status = order.Cancelled
		}
	}
	if _, err := svc.Create(ctx, uuid.New(), "key", basket); !errors.Is(err, order.ErrCancelled) {
		t.Errorf("err = %v", err)
	}
	if len(store.events) != 0 {
		t.Error("a cancelled order published an event")
	}
}

func TestCancel(t *testing.T) {
	svc, _, catalog := setup()
	user, stranger := uuid.New(), uuid.New()
	o, err := svc.Create(ctx, user, "key", basket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Cancel(ctx, o.ID, &stranger); !errors.Is(err, order.ErrNotFound) {
		t.Errorf("a stranger cancelled the order: %v", err)
	}
	if o, err = svc.Cancel(ctx, o.ID, &user); err != nil || o.Status != order.Cancelled || catalog.reserved[o.ID] {
		t.Errorf("cancel = %s, %v, still reserved: %v", o.Status, err, catalog.reserved[o.ID])
	}
	if o, err = svc.Cancel(ctx, o.ID, &user); err != nil || o.Status != order.Cancelled {
		t.Errorf("second cancel = %s, %v", o.Status, err)
	}
	if o, err = svc.Confirm(ctx, o.ID); err != nil || o.Status != order.Cancelled {
		t.Errorf("a cancelled order was confirmed: %s, %v", o.Status, err)
	}
}

func TestReconcile(t *testing.T) {
	svc, store, catalog := setup()
	user := uuid.New()
	// One cancellation and one checkout are cut short by an outage.
	cancelled, err := svc.Create(ctx, user, "a", basket)
	if err != nil {
		t.Fatal(err)
	}
	catalog.err = errDown
	if o, err := svc.Cancel(ctx, cancelled.ID, nil); err != nil || o.Status != order.Cancelling {
		t.Fatalf("cancel during an outage = %s, %v", o.Status, err)
	}
	_, _ = svc.Create(ctx, user, "b", basket)

	if n, err := svc.Reconcile(ctx); n != 0 || err != nil {
		t.Errorf("recent orders were touched: %d, %v", n, err)
	}
	for _, o := range store.orders {
		o.UpdatedAt = time.Now().Add(-time.Hour)
	}
	if n, err := svc.Reconcile(ctx); n != 0 || err == nil {
		t.Errorf("during the outage: %d, %v", n, err)
	}
	catalog.err = nil
	if n, err := svc.Reconcile(ctx); n != 2 || err != nil {
		t.Errorf("after the outage: %d, %v", n, err)
	}
	for _, o := range store.orders {
		if o.Status != order.Cancelled {
			t.Errorf("order left in %s", o.Status)
		}
	}
	if len(catalog.reserved) != 0 {
		t.Error("stock is still reserved")
	}
}
