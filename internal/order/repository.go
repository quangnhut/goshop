package order

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"github.com/quangnhut/goshop/internal/order/db"
	"github.com/quangnhut/goshop/internal/platform/events"
	"github.com/quangnhut/goshop/internal/platform/postgres"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations returns the schema of this service.
func Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations") // cannot fail: the path is embedded above
	return sub
}

// Repository is the PostgreSQL Store.
type Repository struct {
	pool *pgxpool.Pool
	q    *db.Queries
}

// NewRepository returns a Repository.
func NewRepository(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool, q: db.New(pool)} }

// Create implements Store.
func (r *Repository) Create(ctx context.Context, p db.InsertOrderParams, items []Item) (Order, error) {
	var existing bool
	err := postgres.InTx(ctx, r.pool, func(tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		n, err := q.InsertOrder(ctx, p)
		if err != nil {
			return err
		}
		if existing = n == 0; existing {
			return nil
		}
		for _, it := range items {
			if err := q.InsertOrderItem(ctx, db.InsertOrderItemParams{OrderID: p.ID, ProductID: it.ProductID, Quantity: it.Quantity}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Order{}, err
	}
	if !existing {
		return r.Order(ctx, p.ID)
	}
	o, err := r.q.GetOrderByKey(ctx, db.GetOrderByKeyParams{UserID: p.UserID, IdempotencyKey: p.IdempotencyKey})
	return r.one(ctx, o, err)
}

// Order implements Store.
func (r *Repository) Order(ctx context.Context, id uuid.UUID) (Order, error) {
	o, err := r.q.GetOrder(ctx, id)
	return r.one(ctx, o, err)
}

// Orders implements Store.
func (r *Repository) Orders(ctx context.Context, userID *uuid.UUID, limit, offset int32) ([]Order, int64, error) {
	total, err := r.q.CountOrders(ctx, userID)
	if err != nil || total == 0 {
		return nil, 0, err
	}
	rows, err := r.q.ListOrders(ctx, db.ListOrdersParams{UserID: userID, RowLimit: limit, RowOffset: offset})
	if err != nil {
		return nil, 0, err
	}
	out, err := r.withItems(ctx, rows)
	return out, total, err
}

// OrdersAfter implements Store.
func (r *Repository) OrdersAfter(ctx context.Context, after uuid.UUID, limit int32) ([]Order, error) {
	rows, err := r.q.ListOrdersAfter(ctx, db.ListOrdersAfterParams{ID: after, Limit: limit})
	if err != nil {
		return nil, err
	}
	return r.withItems(ctx, rows)
}

// Stale implements Store.
func (r *Repository) Stale(ctx context.Context, olderThan time.Time, limit int32) ([]uuid.UUID, error) {
	rows, err := r.q.ListStaleOrders(ctx, db.ListStaleOrdersParams{OlderThan: olderThan, RowLimit: limit})
	ids := make([]uuid.UUID, len(rows))
	for i, o := range rows {
		ids[i] = o.ID
	}
	return ids, err
}

// ResendUnconfirmed implements Store.
func (r *Repository) ResendUnconfirmed(ctx context.Context, olderThan time.Time, limit int32) (int64, error) {
	return r.q.ResendUnconfirmed(ctx, db.ResendUnconfirmedParams{
		OlderThan: olderThan, RowLimit: limit, EventType: events.TypeOrderCreated,
	})
}

// Place implements Store.
func (r *Repository) Place(ctx context.Context, id uuid.UUID, total int64, lines []Snapshot, ev events.OrderCreated) (bool, error) {
	payload, err := json.Marshal(ev)
	if err != nil {
		return false, err
	}
	// Saving the trace context lets the worker continue this request's trace.
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	traceContext, err := json.Marshal(carrier)
	if err != nil {
		return false, err
	}

	var placed bool
	err = postgres.InTx(ctx, r.pool, func(tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		n, err := q.PlaceOrder(ctx, db.PlaceOrderParams{ID: id, Total: total})
		if err != nil || n == 0 {
			return err
		}
		placed = true
		for _, l := range lines {
			if err := q.SetItemSnapshot(ctx, db.SetItemSnapshotParams{
				OrderID: id, ProductID: l.ProductID, Name: l.Name, UnitPrice: l.UnitPrice,
			}); err != nil {
				return err
			}
		}
		return q.InsertOutbox(ctx, db.InsertOutboxParams{
			EventType: events.TypeOrderCreated, Payload: payload, TraceContext: traceContext,
		})
	})
	return placed && err == nil, err
}

// Transition implements Store.
func (r *Repository) Transition(ctx context.Context, id uuid.UUID, to, reason string, from ...string) (bool, error) {
	n, err := r.q.TransitionOrder(ctx, db.TransitionOrderParams{ID: id, ToStatus: to, Reason: reason, FromStatuses: from})
	return n == 1, err
}

// DrainOutbox passes the oldest events to publish and deletes them once it succeeds.
// A crash in between publishes them again, so delivery is at least once.
func (r *Repository) DrainOutbox(ctx context.Context, limit int32, publish func([]db.Outbox) error) (int, error) {
	var n int
	err := postgres.InTx(ctx, r.pool, func(tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, err := q.LockOutboxBatch(ctx, limit)
		if err != nil || len(rows) == 0 {
			return err
		}
		if err := publish(rows); err != nil {
			return err
		}
		ids := make([]int64, len(rows))
		for i, row := range rows {
			ids[i] = row.ID
		}
		n = len(rows)
		return q.DeleteOutbox(ctx, ids)
	})
	return n, err
}

func (r *Repository) one(ctx context.Context, o db.Order, err error) (Order, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return Order{}, ErrNotFound
	}
	if err != nil {
		return Order{}, err
	}
	list, err := r.withItems(ctx, []db.Order{o})
	if err != nil {
		return Order{}, err
	}
	return list[0], nil
}

func (r *Repository) withItems(ctx context.Context, rows []db.Order) ([]Order, error) {
	out := make([]Order, len(rows))
	ids := make([]uuid.UUID, len(rows))
	index := make(map[uuid.UUID]int, len(rows))
	for i, o := range rows {
		out[i].Order, ids[i], index[o.ID] = o, o.ID, i
	}
	items, err := r.q.ListItemsForOrders(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		o := &out[index[it.OrderID]]
		o.Items = append(o.Items, it)
	}
	return out, nil
}
