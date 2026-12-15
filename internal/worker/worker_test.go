package worker_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"

	orderv1 "github.com/quangnhut/goshop/gen/goshop/order/v1"
	userv1 "github.com/quangnhut/goshop/gen/goshop/user/v1"
	"github.com/quangnhut/goshop/internal/platform/events"
	"github.com/quangnhut/goshop/internal/testutil"
	"github.com/quangnhut/goshop/internal/worker"
)

var ctx = context.Background()

func options(name string) worker.Options {
	return worker.Options{
		Name: name, Workers: 4, MaxAttempts: 3, BaseBackoff: time.Millisecond,
		JobTimeout: time.Second, ClaimIdle: 200 * time.Millisecond,
	}
}

func publish(t *testing.T, rdb *redis.Client, n int) {
	t.Helper()
	for i := range n {
		if err := rdb.XAdd(ctx, &redis.XAddArgs{Stream: events.OrdersStream, Values: map[string]any{
			events.FieldType: events.TypeOrderCreated, events.FieldPayload: fmt.Sprintf(`{"order_id":"%d"}`, i), events.FieldTrace: "{}",
		}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
}

// start runs a consumer and returns a function that stops it gracefully.
func start(t *testing.T, rdb *redis.Client, name string, h worker.Handler) (stop func()) {
	t.Helper()
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = worker.NewConsumer(rdb, h, options(name)).Run(runCtx); close(done) }()
	stop = sync.OnceFunc(func() { cancel(); <-done })
	t.Cleanup(stop)
	return stop
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for: %s", what)
}

func TestConsumerRetriesThenSucceeds(t *testing.T) {
	rdb := testutil.Redis(t, 3)
	publish(t, rdb, 1)
	var calls atomic.Int32
	start(t, rdb, "w", func(context.Context, string, []byte) error {
		switch calls.Add(1) {
		case 1:
			return errors.New("temporary")
		case 2:
			panic("bug") // must not kill the worker
		}
		return nil
	})
	eventually(t, "stream to drain", func() bool { return rdb.XLen(ctx, events.OrdersStream).Val() == 0 })
	if calls.Load() != 3 || rdb.XLen(ctx, events.DeadLetterStream).Val() != 0 {
		t.Errorf("calls = %d, dead = %d", calls.Load(), rdb.XLen(ctx, events.DeadLetterStream).Val())
	}
}

func TestDeadLetterAndReplay(t *testing.T) {
	rdb := testutil.Redis(t, 3)
	publish(t, rdb, 1)
	var fixed atomic.Bool
	var done atomic.Int32
	start(t, rdb, "w", func(context.Context, string, []byte) error {
		if !fixed.Load() {
			return errors.New("mail server is down")
		}
		done.Add(1)
		return nil
	})
	eventually(t, "dead letter", func() bool { return rdb.XLen(ctx, events.DeadLetterStream).Val() == 1 })
	if n := rdb.XLen(ctx, events.OrdersStream).Val(); n != 0 {
		t.Errorf("%d events left in the main stream", n)
	}
	var out bytes.Buffer
	if err := worker.ListDeadLetters(ctx, rdb, &out, 10); err != nil || !strings.Contains(out.String(), "mail server is down") {
		t.Errorf("list = %q, %v", out.String(), err)
	}
	fixed.Store(true)
	if n, err := worker.ReplayDeadLetters(ctx, rdb, 10); n != 1 || err != nil {
		t.Fatalf("replay = %d, %v", n, err)
	}
	eventually(t, "replayed event", func() bool { return done.Load() == 1 })
	if n := rdb.XLen(ctx, events.DeadLetterStream).Val(); n != 0 {
		t.Errorf("%d dead letters left", n)
	}
}

func TestKilledWorkerLosesNothing(t *testing.T) {
	rdb := testutil.Redis(t, 3)
	const total = 20
	publish(t, rdb, total)
	// A worker that read events and was then killed: they are pending, but never acknowledged.
	if err := rdb.XGroupCreateMkStream(ctx, events.OrdersStream, events.WorkerGroup, "0").Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group: events.WorkerGroup, Consumer: "killed", Streams: []string{events.OrdersStream, ">"}, Count: 5,
	}).Err(); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[string]bool{}
	start(t, rdb, "survivor", func(_ context.Context, _ string, payload []byte) error {
		mu.Lock()
		defer mu.Unlock()
		seen[string(payload)] = true
		return nil
	})
	eventually(t, "all events", func() bool { mu.Lock(); defer mu.Unlock(); return len(seen) == total })
}

func TestShutdownFinishesRunningJobs(t *testing.T) {
	rdb := testutil.Redis(t, 3)
	publish(t, rdb, 1)
	started := make(chan struct{})
	var finished atomic.Bool
	stop := start(t, rdb, "w", func(jobCtx context.Context, _ string, _ []byte) error {
		close(started)
		time.Sleep(100 * time.Millisecond)
		finished.Store(jobCtx.Err() == nil)
		return nil
	})
	<-started
	stop()
	if !finished.Load() || rdb.XLen(ctx, events.OrdersStream).Val() != 0 {
		t.Error("the running job was not completed before shutdown")
	}
}

type fakeOrders struct {
	orderv1.OrderServiceClient
	status string
}

func (f fakeOrders) ConfirmOrder(_ context.Context, r *orderv1.ConfirmOrderRequest, _ ...grpc.CallOption) (*orderv1.Order, error) {
	return &orderv1.Order{Id: r.GetId(), Status: f.status, Total: 500, Items: []*orderv1.OrderItem{{Name: "Thing", UnitPrice: 250, Quantity: 2}}}, nil
}

type fakeUsers struct{ userv1.UserServiceClient }

func (fakeUsers) GetUser(context.Context, *userv1.GetUserRequest, ...grpc.CallOption) (*userv1.User, error) {
	return &userv1.User{Email: "an@example.com", Name: "An"}, nil
}

type fakeMail struct {
	sent []string
	err  error
}

func (f *fakeMail) Send(_ context.Context, to, _, body string) error {
	if f.err == nil {
		f.sent = append(f.sent, to+"\n"+body)
	}
	return f.err
}

type sentLog map[string]bool

func (s sentLog) WasSent(_ context.Context, id string) (bool, error) { return s[id], nil }
func (s sentLog) MarkSent(_ context.Context, id string) error        { s[id] = true; return nil }

func TestNotifier(t *testing.T) {
	payload := []byte(`{"order_id":"o1","user_id":"u1"}`)
	mail := &fakeMail{err: errors.New("down")}
	n := &worker.Notifier{Orders: fakeOrders{status: "confirmed"}, Users: fakeUsers{}, Mail: mail, Sent: sentLog{}}
	if err := n.Handle(ctx, events.TypeOrderCreated, payload); err == nil {
		t.Error("a failed email must be retried")
	}
	mail.err = nil
	for range 2 { // delivered twice, emailed once
		if err := n.Handle(ctx, events.TypeOrderCreated, payload); err != nil {
			t.Fatal(err)
		}
	}
	if len(mail.sent) != 1 || !strings.HasPrefix(mail.sent[0], "an@example.com") || !strings.Contains(mail.sent[0], "2 x Thing: 500") {
		t.Errorf("sent = %q", mail.sent)
	}

	n.Orders, n.Sent = fakeOrders{status: "cancelled"}, sentLog{}
	if err := n.Handle(ctx, events.TypeOrderCreated, payload); err != nil || len(mail.sent) != 1 {
		t.Errorf("cancelled order: err %v, %d emails", err, len(mail.sent))
	}
	if n.Handle(ctx, "order.unknown", payload) == nil || n.Handle(ctx, events.TypeOrderCreated, []byte("{")) == nil {
		t.Error("bad events must fail")
	}
}
