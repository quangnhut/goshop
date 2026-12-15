// Package worker processes order events from Redis Streams.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/quangnhut/goshop/internal/platform/events"
	"github.com/quangnhut/goshop/internal/platform/telemetry"
)

var (
	jobs = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "goshop_jobs_total", Help: "Processed events by result: done, retried or dead.",
	}, []string{"result"})
	jobDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "goshop_job_duration_seconds", Help: "Duration of one processing attempt.", Buckets: prometheus.DefBuckets,
	})
	deadLetters = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "goshop_dead_letters", Help: "Events waiting in the dead-letter stream.",
	})
)

// Handler processes one event. Events are delivered at least once, so it must be idempotent.
type Handler func(ctx context.Context, eventType string, payload []byte) error

// Options tunes a Consumer.
type Options struct {
	Name        string        // unique per replica
	Workers     int           // events processed at the same time
	MaxAttempts int           // attempts before an event is dead-lettered
	BaseBackoff time.Duration // delay before the second attempt; doubles each time
	JobTimeout  time.Duration // limit for one attempt
	// ClaimIdle is how long an event may stay unacknowledged before another
	// replica takes it over. It must exceed the time all attempts can take.
	ClaimIdle time.Duration
}

// DefaultOptions returns the production settings.
func DefaultOptions(name string) Options {
	return Options{
		Name: name, Workers: 8, MaxAttempts: 3, BaseBackoff: time.Second,
		JobTimeout: 10 * time.Second, ClaimIdle: 2 * time.Minute,
	}
}

// Consumer runs a worker pool over a Redis Streams consumer group. An event stays in the
// stream until it is processed or dead-lettered, so killing a worker loses nothing.
type Consumer struct {
	rdb    *redis.Client
	handle Handler
	opt    Options
}

// NewConsumer returns a Consumer.
func NewConsumer(rdb *redis.Client, handle Handler, opt Options) *Consumer {
	return &Consumer{rdb: rdb, handle: handle, opt: opt}
}

// Run processes events until ctx is cancelled, then waits for running jobs.
func (c *Consumer) Run(ctx context.Context) error {
	queue := make(chan redis.XMessage) // unbuffered: only read what workers can take
	var wg sync.WaitGroup
	for range c.opt.Workers {
		wg.Go(func() {
			for msg := range queue {
				c.process(ctx, msg)
			}
		})
	}
	c.poll(ctx, queue)
	close(queue)
	wg.Wait()
	return nil
}

func (c *Consumer) poll(ctx context.Context, queue chan<- redis.XMessage) {
	quiet := telemetry.Untraced(ctx)
	var lastClaim time.Time
	ready := false
	for ctx.Err() == nil {
		if !ready {
			// Also covers a Redis that was restored without the consumer group.
			if err := c.ensureGroup(quiet); err != nil {
				c.pause(ctx, "create consumer group", err)
				continue
			}
			ready = true
		}
		var (
			msgs []redis.XMessage
			err  error
		)
		if time.Since(lastClaim) > c.opt.ClaimIdle/4 {
			lastClaim = time.Now()
			msgs, err = c.claimAbandoned(quiet)
		} else {
			msgs, err = c.readNew(quiet)
		}
		if err != nil {
			ready = false
			c.pause(ctx, "read events", err)
			continue
		}
		for _, m := range msgs {
			select {
			case queue <- m:
			case <-ctx.Done():
				return // the rest stays pending and is claimed later
			}
		}
	}
}

func (c *Consumer) pause(ctx context.Context, action string, err error) {
	if ctx.Err() != nil {
		return
	}
	slog.ErrorContext(ctx, "could not "+action, "error", err)
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
	}
}

func (c *Consumer) ensureGroup(ctx context.Context) error {
	err := c.rdb.XGroupCreateMkStream(ctx, events.OrdersStream, events.WorkerGroup, "0").Err()
	if err != nil && strings.HasPrefix(err.Error(), "BUSYGROUP") {
		return nil
	}
	return err
}

func (c *Consumer) readNew(ctx context.Context) ([]redis.XMessage, error) {
	streams, err := c.rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group: events.WorkerGroup, Consumer: c.opt.Name, Streams: []string{events.OrdersStream, ">"},
		Count: int64(c.opt.Workers), Block: time.Second,
	}).Result()
	if errors.Is(err, redis.Nil) || (err == nil && len(streams) == 0) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return streams[0].Messages, nil
}

func (c *Consumer) claimAbandoned(ctx context.Context) ([]redis.XMessage, error) {
	if n, err := c.rdb.XLen(ctx, events.DeadLetterStream).Result(); err == nil {
		deadLetters.Set(float64(n))
	}
	msgs, _, err := c.rdb.XAutoClaim(ctx, &redis.XAutoClaimArgs{
		Stream: events.OrdersStream, Group: events.WorkerGroup, Consumer: c.opt.Name,
		MinIdle: c.opt.ClaimIdle, Start: "0-0", Count: int64(c.opt.Workers),
	}).Result()
	if len(msgs) > 0 {
		slog.InfoContext(ctx, "claimed abandoned events", "count", len(msgs))
	}
	return msgs, err
}

// process runs one event through its attempts. Cancelling stop ends the waiting between
// attempts, but a running attempt always finishes.
func (c *Consumer) process(stop context.Context, msg redis.XMessage) {
	eventType := field(msg, events.FieldType)
	carrier := propagation.MapCarrier{}
	_ = json.Unmarshal([]byte(field(msg, events.FieldTrace)), &carrier) // a bad trace context only costs the link
	ctx := otel.GetTextMapPropagator().Extract(context.WithoutCancel(stop), carrier)
	ctx, span := otel.Tracer("goshop/worker").Start(ctx, "process "+eventType, trace.WithSpanKind(trace.SpanKindConsumer))
	defer span.End()

	var err error
	for attempt := 1; attempt <= c.opt.MaxAttempts; attempt++ {
		if err = c.attempt(ctx, eventType, []byte(field(msg, events.FieldPayload))); err == nil {
			jobs.WithLabelValues("done").Inc()
			if err := c.finish(ctx, msg, nil); err != nil {
				slog.ErrorContext(ctx, "could not acknowledge event, it will be redelivered", "id", msg.ID, "error", err)
			}
			return
		}
		slog.WarnContext(ctx, "event failed", "id", msg.ID, "type", eventType, "attempt", attempt, "error", err)
		if attempt == c.opt.MaxAttempts {
			break
		}
		jobs.WithLabelValues("retried").Inc()
		select {
		case <-stop.Done():
			return // still pending: another replica will claim it
		case <-time.After(backoff(c.opt.BaseBackoff, attempt)):
		}
	}
	span.SetStatus(codes.Error, err.Error())
	jobs.WithLabelValues("dead").Inc()
	if dlqErr := c.finish(ctx, msg, err); dlqErr != nil {
		slog.ErrorContext(ctx, "could not dead-letter event, it will be redelivered", "id", msg.ID, "error", dlqErr)
		return
	}
	slog.ErrorContext(ctx, "event moved to the dead-letter stream", "id", msg.ID, "type", eventType, "error", err)
}

func (c *Consumer) attempt(ctx context.Context, eventType string, payload []byte) (err error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, c.opt.JobTimeout)
	defer func() {
		if p := recover(); p != nil {
			slog.ErrorContext(ctx, "panic", "panic", p, "stack", string(debug.Stack()))
			err = fmt.Errorf("panic: %v", p)
		}
		cancel()
		jobDuration.Observe(time.Since(start).Seconds())
	}()
	return c.handle(ctx, eventType, payload)
}

// finish removes the event from the stream. With a cause, it is copied to the
// dead-letter stream in the same transaction.
func (c *Consumer) finish(ctx context.Context, msg redis.XMessage, cause error) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := c.rdb.TxPipelined(ctx, func(p redis.Pipeliner) error {
		if cause != nil {
			msg.Values[events.FieldError] = cause.Error()
			p.XAdd(ctx, &redis.XAddArgs{Stream: events.DeadLetterStream, Values: msg.Values})
		}
		p.XAck(ctx, events.OrdersStream, events.WorkerGroup, msg.ID)
		p.XDel(ctx, events.OrdersStream, msg.ID)
		return nil
	})
	return err
}

// backoff doubles per attempt. Jitter spreads out retries that failed together.
func backoff(base time.Duration, attempt int) time.Duration {
	d := base << (attempt - 1)
	return d + rand.N(d/2+1) //nolint:gosec // jitter needs no secure randomness
}

func field(m redis.XMessage, name string) string {
	s, _ := m.Values[name].(string)
	return s
}
