// Package order owns orders and drives the checkout saga:
//
//	pending ──reserve stock──▶ placed ──worker──▶ confirmed
//	   │                          │                   │
//	   ├─▶ rejected               └──────┬────────────┘
//	   └────────────▶ cancelling ◀───────┘
//	                      └──release stock──▶ cancelled
//
// Every step is idempotent and every transition is a compare-and-set on the status, so
// a step interrupted by a crash is finished by a client retry or by Reconcile.
package order

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"

	"github.com/quangnhut/goshop/internal/order/db"
	"github.com/quangnhut/goshop/internal/platform/apperr"
	"github.com/quangnhut/goshop/internal/platform/events"
	"github.com/quangnhut/goshop/internal/product"
)

// Order statuses.
const (
	Pending    = "pending"
	Placed     = "placed"
	Confirmed  = "confirmed"
	Rejected   = "rejected"
	Cancelling = "cancelling"
	Cancelled  = "cancelled"
)

// Errors returned by Service.
var (
	ErrNotFound      = apperr.New(codes.NotFound, "ORDER_NOT_FOUND", "order not found")
	ErrKeyReused     = apperr.New(codes.FailedPrecondition, "IDEMPOTENCY_KEY_REUSED", "idempotency key was already used for a different order")
	ErrCancelled     = apperr.New(codes.Aborted, "ORDER_CANCELLED", "the order was cancelled before it was completed")
	ErrNotCancelable = apperr.New(codes.FailedPrecondition, "ORDER_NOT_CANCELABLE", "order can no longer be cancelled")
)

const (
	// sagaTimeout bounds the work that continues after a client disconnects.
	sagaTimeout = 10 * time.Second
	// staleAfter is when an unfinished order counts as abandoned. It is far
	// longer than sagaTimeout, so a running checkout is never interrupted.
	staleAfter = 2 * time.Minute
	// unconfirmedAfter is when the event of a placed order counts as lost. Redis syncs to
	// disk once per second, so a power cut can drop events that had left the outbox.
	unconfirmedAfter = 10 * time.Minute

	reconcileBatch = 100
	exportBatch    = 500
)

// Order is an order with its lines.
type Order struct {
	db.Order
	Items []db.OrderItem
}

// Item is a requested line.
type Item struct {
	ProductID uuid.UUID
	Quantity  int32
}

// Snapshot is a reserved line with the name and price at the time of sale.
type Snapshot struct {
	ProductID uuid.UUID
	Name      string
	UnitPrice int64
	Quantity  int32
}

// Store persists orders.
type Store interface {
	// Create inserts a pending order. When the key was used before, it returns the existing order.
	Create(ctx context.Context, p db.InsertOrderParams, items []Item) (Order, error)
	Order(ctx context.Context, id uuid.UUID) (Order, error)
	Orders(ctx context.Context, userID *uuid.UUID, limit, offset int32) ([]Order, int64, error)
	OrdersAfter(ctx context.Context, after uuid.UUID, limit int32) ([]Order, error)
	Stale(ctx context.Context, olderThan time.Time, limit int32) ([]uuid.UUID, error)
	// ResendUnconfirmed publishes the event of old placed orders again, once per order.
	ResendUnconfirmed(ctx context.Context, olderThan time.Time, limit int32) (int64, error)
	// Place completes a pending order and stores ev in the outbox, in one
	// transaction. It reports false if the order was no longer pending.
	Place(ctx context.Context, id uuid.UUID, total int64, lines []Snapshot, ev events.OrderCreated) (bool, error)
	// Transition moves the order to status to, if it is in one of from.
	Transition(ctx context.Context, id uuid.UUID, to, reason string, from ...string) (bool, error)
}

// Catalog reserves stock. Both calls are idempotent per order.
type Catalog interface {
	Reserve(ctx context.Context, orderID uuid.UUID, items []Item) ([]Snapshot, error)
	Release(ctx context.Context, orderID uuid.UUID) error
}

// Service implements the order rules.
type Service struct {
	store   Store
	catalog Catalog
}

// NewService returns a Service.
func NewService(store Store, catalog Catalog) *Service {
	return &Service{store: store, catalog: catalog}
}

// Create places an order. Repeating a call with the same key returns the same order, or
// carries on if the first attempt was interrupted.
func (s *Service) Create(ctx context.Context, userID uuid.UUID, key string, items []Item) (Order, error) {
	items, err := normalize(items)
	if err != nil {
		return Order{}, err
	}
	if key == "" {
		return Order{}, apperr.Invalid("idempotency key is required")
	}
	hash, err := hashItems(items)
	if err != nil {
		return Order{}, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return Order{}, err
	}

	// From here on, finish even if the client disconnects.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sagaTimeout)
	defer cancel()

	o, err := s.store.Create(ctx, db.InsertOrderParams{ID: id, UserID: userID, IdempotencyKey: key, RequestHash: hash}, items)
	if err != nil {
		return Order{}, err
	}
	if !bytes.Equal(o.RequestHash, hash) {
		return Order{}, ErrKeyReused
	}
	if o.Status == Pending {
		return s.place(ctx, o.ID, userID, items)
	}
	return outcome(o)
}

func (s *Service) place(ctx context.Context, id, userID uuid.UUID, items []Item) (Order, error) {
	lines, err := s.catalog.Reserve(ctx, id, items)
	switch {
	case errors.Is(err, product.ErrInsufficientStock), errors.Is(err, product.ErrNotFound):
		rejection, _ := errors.AsType[*apperr.Error](err)
		if _, dbErr := s.store.Transition(ctx, id, Rejected, rejection.Reason, Pending); dbErr != nil {
			return Order{}, dbErr
		}
		return Order{}, err
	case errors.Is(err, product.ErrReleased):
		return Order{}, ErrCancelled
	case err != nil:
		// The outcome is unknown. The order stays pending until a retry or Reconcile.
		return Order{}, fmt.Errorf("reserve stock: %w", err)
	}

	var total int64
	for _, l := range lines {
		total += l.UnitPrice * int64(l.Quantity)
	}
	if _, err := s.store.Place(ctx, id, total, lines, events.OrderCreated{OrderID: id.String(), UserID: userID.String()}); err != nil {
		return Order{}, err
	}
	// Read the order back: if a concurrent retry or Reconcile got there first, its
	// result is the one that counts.
	o, err := s.store.Order(ctx, id)
	if err != nil {
		return Order{}, err
	}
	return outcome(o)
}

// outcome repeats the answer the original request got.
func outcome(o Order) (Order, error) {
	switch o.Status {
	case Rejected:
		if o.RejectReason == product.ErrNotFound.Reason {
			return Order{}, product.ErrNotFound
		}
		return Order{}, product.ErrInsufficientStock
	case Cancelling, Cancelled:
		if o.Total == 0 && len(o.Items) > 0 && o.Items[0].Name == "" { // never placed
			return Order{}, ErrCancelled
		}
	}
	return o, nil
}

// Get returns an order. With owner set, other users' orders look like missing ones.
func (s *Service) Get(ctx context.Context, id uuid.UUID, owner *uuid.UUID) (Order, error) {
	o, err := s.store.Order(ctx, id)
	if err != nil {
		return Order{}, err
	}
	if owner != nil && o.UserID != *owner {
		return Order{}, ErrNotFound
	}
	return o, nil
}

// List returns one page of orders, newest first, and the total count.
func (s *Service) List(ctx context.Context, owner *uuid.UUID, limit, offset int32) ([]Order, int64, error) {
	return s.store.Orders(ctx, owner, limit, offset)
}

// Cancel cancels an order and returns its stock. If product-service is down, the order
// stays in "cancelling" and Reconcile finishes the job.
func (s *Service) Cancel(ctx context.Context, id uuid.UUID, owner *uuid.UUID) (Order, error) {
	if _, err := s.Get(ctx, id, owner); err != nil {
		return Order{}, err
	}
	moved, err := s.store.Transition(ctx, id, Cancelling, "", Placed, Confirmed)
	if err != nil {
		return Order{}, err
	}
	if moved {
		if err := s.finishCancel(ctx, id); err != nil {
			slog.WarnContext(ctx, "cancellation will be retried", "order_id", id, "error", err)
		}
	}
	o, err := s.store.Order(ctx, id)
	if err != nil {
		return Order{}, err
	}
	if o.Status != Cancelling && o.Status != Cancelled {
		return Order{}, ErrNotCancelable
	}
	return o, nil
}

func (s *Service) finishCancel(ctx context.Context, id uuid.UUID) error {
	if err := s.catalog.Release(ctx, id); err != nil {
		return fmt.Errorf("release stock: %w", err)
	}
	_, err := s.store.Transition(ctx, id, Cancelled, "", Cancelling)
	return err
}

// Confirm marks a placed order as confirmed and returns its current state.
func (s *Service) Confirm(ctx context.Context, id uuid.UUID) (Order, error) {
	if _, err := s.store.Transition(ctx, id, Confirmed, "", Placed); err != nil {
		return Order{}, err
	}
	return s.store.Order(ctx, id)
}

// Export calls fn for every order, oldest first, holding one batch in memory.
func (s *Service) Export(ctx context.Context, fn func(Order) error) error {
	var after uuid.UUID
	for {
		batch, err := s.store.OrdersAfter(ctx, after, exportBatch)
		if err != nil {
			return err
		}
		for _, o := range batch {
			if err := fn(o); err != nil {
				return err
			}
		}
		if len(batch) < exportBatch {
			return nil
		}
		after = batch[len(batch)-1].ID
	}
}

// Reconcile cancels abandoned checkouts, finishes interrupted cancellations and publishes
// lost events again. It is safe to run on several replicas at once. It returns how many
// orders it touched.
func (s *Service) Reconcile(ctx context.Context) (int, error) {
	ids, err := s.store.Stale(ctx, time.Now().Add(-staleAfter), reconcileBatch)
	if err != nil {
		return 0, err
	}
	var (
		done int
		errs []error
	)
	for _, id := range ids {
		_, err := s.store.Transition(ctx, id, Cancelling, "", Pending)
		if err == nil {
			err = s.finishCancel(ctx, id)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("order %s: %w", id, err))
			continue
		}
		done++
	}
	resent, err := s.store.ResendUnconfirmed(ctx, time.Now().Add(-unconfirmedAfter), reconcileBatch)
	return done + int(resent), errors.Join(append(errs, err)...)
}

// normalize merges duplicate products and sorts, so equal orders hash equally.
func normalize(items []Item) ([]Item, error) {
	if len(items) == 0 {
		return nil, apperr.Invalid("order has no items")
	}
	out := slices.Clone(items)
	slices.SortFunc(out, func(a, b Item) int { return bytes.Compare(a.ProductID[:], b.ProductID[:]) })
	n := 0
	for i, it := range out {
		if it.Quantity <= 0 {
			return nil, apperr.Invalid("quantity must be positive")
		}
		if i > 0 && it.ProductID == out[n-1].ProductID {
			out[n-1].Quantity += it.Quantity
			continue
		}
		out[n] = it
		n++
	}
	return out[:n], nil
}

func hashItems(items []Item) ([]byte, error) {
	raw, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256(raw)
	return h[:], nil
}
