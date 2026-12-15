package order

import (
	"context"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/quangnhut/goshop/internal/order/db"
	"github.com/quangnhut/goshop/internal/platform/events"
	"github.com/quangnhut/goshop/internal/platform/telemetry"
)

const (
	relayInterval     = 250 * time.Millisecond
	relayBatch        = 100
	reconcileInterval = 30 * time.Second
)

// RunRelay moves events from the outbox to Redis Streams until ctx is cancelled.
func RunRelay(ctx context.Context, repo *Repository, rdb *redis.Client) error {
	return every(ctx, relayInterval, "outbox relay failed", func(ctx context.Context) error {
		for {
			n, err := repo.DrainOutbox(ctx, relayBatch, func(rows []db.Outbox) error { return publish(ctx, rdb, rows) })
			if err != nil || n < relayBatch {
				return err
			}
		}
	})
}

// RunReconciler settles abandoned orders until ctx is cancelled.
func RunReconciler(ctx context.Context, svc *Service) error {
	return every(ctx, reconcileInterval, "reconcile failed", func(ctx context.Context) error {
		n, err := svc.Reconcile(ctx)
		if n > 0 {
			slog.InfoContext(ctx, "reconciled orders", "count", n)
		}
		return err
	})
}

func publish(ctx context.Context, rdb *redis.Client, rows []db.Outbox) error {
	_, err := rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for _, row := range rows {
			p.XAdd(ctx, &redis.XAddArgs{Stream: events.OrdersStream, Values: map[string]any{
				events.FieldType: row.EventType, events.FieldPayload: row.Payload, events.FieldTrace: row.TraceContext,
			}})
		}
		return nil
	})
	return err
}

// every calls fn on each tick. Failures are logged and retried on the next one.
func every(ctx context.Context, interval time.Duration, failure string, fn func(context.Context) error) error {
	ctx = telemetry.Untraced(ctx)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			if err := fn(ctx); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, failure, "error", err)
			}
		}
	}
}
