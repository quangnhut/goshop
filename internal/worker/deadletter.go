package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/redis/go-redis/v9"

	"github.com/quangnhut/goshop/internal/platform/events"
)

// ListDeadLetters writes up to limit dead events to w, one JSON object per line.
func ListDeadLetters(ctx context.Context, rdb *redis.Client, w io.Writer, limit int64) error {
	msgs, err := rdb.XRangeN(ctx, events.DeadLetterStream, "-", "+", limit).Result()
	if err != nil {
		return fmt.Errorf("read dead letters: %w", err)
	}
	enc := json.NewEncoder(w)
	for _, m := range msgs {
		if err := enc.Encode(map[string]string{
			"id": m.ID, "type": field(m, events.FieldType), "payload": field(m, events.FieldPayload), "error": field(m, events.FieldError),
		}); err != nil {
			return err
		}
	}
	return nil
}

// ReplayDeadLetters moves up to limit dead events back for processing.
func ReplayDeadLetters(ctx context.Context, rdb *redis.Client, limit int64) (int, error) {
	msgs, err := rdb.XRangeN(ctx, events.DeadLetterStream, "-", "+", limit).Result()
	if err != nil {
		return 0, fmt.Errorf("read dead letters: %w", err)
	}
	for i, m := range msgs {
		delete(m.Values, events.FieldError)
		if _, err := rdb.TxPipelined(ctx, func(p redis.Pipeliner) error {
			p.XAdd(ctx, &redis.XAddArgs{Stream: events.OrdersStream, Values: m.Values})
			p.XDel(ctx, events.DeadLetterStream, m.ID)
			return nil
		}); err != nil {
			return i, fmt.Errorf("replay %s: %w", m.ID, err)
		}
	}
	return len(msgs), nil
}
