package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	orderv1 "github.com/quangnhut/goshop/gen/goshop/order/v1"
	userv1 "github.com/quangnhut/goshop/gen/goshop/user/v1"
	"github.com/quangnhut/goshop/internal/platform/events"
)

// statusConfirmed is order.Confirmed, repeated so that the worker does not link the
// order package and its database driver.
const statusConfirmed = "confirmed"

// Mailer sends an email.
type Mailer interface {
	Send(ctx context.Context, to, subject, body string) error
}

// SentLog remembers which orders were already emailed.
type SentLog interface {
	WasSent(ctx context.Context, orderID string) (bool, error)
	MarkSent(ctx context.Context, orderID string) error
}

// Notifier confirms new orders and emails their customers.
type Notifier struct {
	Orders orderv1.OrderServiceClient
	Users  userv1.UserServiceClient
	Mail   Mailer
	Sent   SentLog
}

// Handle implements Handler.
func (n *Notifier) Handle(ctx context.Context, eventType string, payload []byte) error {
	if eventType != events.TypeOrderCreated {
		return fmt.Errorf("unknown event type %q", eventType)
	}
	var ev events.OrderCreated
	if err := json.Unmarshal(payload, &ev); err != nil {
		return fmt.Errorf("decode event: %w", err)
	}
	o, err := n.Orders.ConfirmOrder(ctx, &orderv1.ConfirmOrderRequest{Id: ev.OrderID})
	if err != nil {
		return fmt.Errorf("confirm order: %w", err)
	}
	if o.GetStatus() != statusConfirmed {
		slog.InfoContext(ctx, "order is no longer active, no email sent", "order_id", ev.OrderID, "status", o.GetStatus())
		return nil
	}
	sent, err := n.Sent.WasSent(ctx, ev.OrderID)
	if err != nil {
		return fmt.Errorf("check sent log: %w", err)
	}
	if sent {
		return nil
	}
	u, err := n.Users.GetUser(ctx, &userv1.GetUserRequest{Id: ev.UserID})
	if err != nil {
		return fmt.Errorf("get customer: %w", err)
	}
	if err := n.Mail.Send(ctx, u.GetEmail(), "Your GoShop order is confirmed", emailBody(u, o)); err != nil {
		return fmt.Errorf("send email: %w", err)
	}
	// A crash right here sends the email twice. That beats never sending it.
	if err := n.Sent.MarkSent(ctx, ev.OrderID); err != nil {
		slog.WarnContext(ctx, "could not update the sent log", "order_id", ev.OrderID, "error", err)
	}
	slog.InfoContext(ctx, "order confirmed", "order_id", ev.OrderID)
	return nil
}

func emailBody(u *userv1.User, o *orderv1.Order) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Hi %s,\r\n\r\nThank you for your order %s.\r\n\r\n", u.GetName(), o.GetId())
	for _, it := range o.GetItems() {
		fmt.Fprintf(&b, "  %d x %s: %d\r\n", it.GetQuantity(), it.GetName(), it.GetUnitPrice()*int64(it.GetQuantity()))
	}
	fmt.Fprintf(&b, "\r\nTotal: %d\r\n", o.GetTotal())
	return b.String()
}

// RedisSentLog is the Redis SentLog.
type RedisSentLog struct{ RDB *redis.Client }

const sentTTL = 7 * 24 * time.Hour

// WasSent implements SentLog.
func (l RedisSentLog) WasSent(ctx context.Context, orderID string) (bool, error) {
	err := l.RDB.Get(ctx, "goshop:mailed:"+orderID).Err()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	return err == nil, err
}

// MarkSent implements SentLog.
func (l RedisSentLog) MarkSent(ctx context.Context, orderID string) error {
	return l.RDB.Set(ctx, "goshop:mailed:"+orderID, 1, sentTTL).Err()
}
