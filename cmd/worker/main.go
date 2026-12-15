// Command worker processes order events and manages the dead-letter stream:
//
//	worker                        process events
//	worker dlq list   [-limit N]  print dead events as JSON lines
//	worker dlq replay [-limit N]  send dead events back for processing
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/redis/go-redis/v9"

	orderv1 "github.com/quangnhut/goshop/gen/goshop/order/v1"
	userv1 "github.com/quangnhut/goshop/gen/goshop/user/v1"
	"github.com/quangnhut/goshop/internal/platform/app"
	"github.com/quangnhut/goshop/internal/platform/auth"
	"github.com/quangnhut/goshop/internal/platform/config"
	"github.com/quangnhut/goshop/internal/platform/grpcx"
	"github.com/quangnhut/goshop/internal/platform/redisx"
	"github.com/quangnhut/goshop/internal/worker"
)

func main() {
	app.Main("worker", serve, map[string]app.Command{"dlq": deadLetters})
}

func deadLetters(ctx context.Context, args []string) error {
	usage := errors.New("usage: worker dlq list|replay [-limit N]")
	if len(args) == 0 {
		return usage
	}
	fs := flag.NewFlagSet("dlq "+args[0], flag.ContinueOnError)
	limit := fs.Int64("limit", 100, "maximum number of events")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	var env config.Env
	url := env.Required("REDIS_URL")
	if err := env.Err(); err != nil {
		return err
	}
	rdb, err := redisx.Open(url)
	if err != nil {
		return err
	}
	defer func() { _ = rdb.Close() }()
	switch args[0] {
	case "list":
		return worker.ListDeadLetters(ctx, rdb, os.Stdout, *limit)
	case "replay":
		n, err := worker.ReplayDeadLetters(ctx, rdb, *limit)
		fmt.Printf("replayed %d events\n", n)
		return err
	}
	return usage
}

func serve(ctx context.Context, health *app.Health) error {
	var env config.Env
	var (
		redisURL  = env.Required("REDIS_URL")
		orderAddr = env.Required("ORDER_ADDR")
		userAddr  = env.Required("USER_ADDR")
		secret    = env.Secret("INTERNAL_AUTH_SECRET")
		smtpAddr  = env.String("SMTP_ADDR", "")
		smtp      = worker.SMTPMailer{
			Addr: smtpAddr, From: env.String("SMTP_FROM", "orders@goshop.local"),
			Username: env.String("SMTP_USERNAME", ""), Password: env.String("SMTP_PASSWORD", ""),
		}
	)
	if err := env.Err(); err != nil {
		return err
	}
	internal, err := auth.NewInternal(secret, "worker")
	if err != nil {
		return err
	}
	rdb, err := redisx.Open(redisURL)
	if err != nil {
		return err
	}
	defer func() { _ = rdb.Close() }()
	orders, err := grpcx.Dial(orderAddr, internal)
	if err != nil {
		return err
	}
	defer func() { _ = orders.Close() }()
	users, err := grpcx.Dial(userAddr, internal)
	if err != nil {
		return err
	}
	defer func() { _ = users.Close() }()
	name, err := os.Hostname()
	if err != nil {
		return err
	}

	notifier := &worker.Notifier{
		Orders: orderv1.NewOrderServiceClient(orders), Users: userv1.NewUserServiceClient(users),
		Mail: mailer(smtp), Sent: worker.RedisSentLog{RDB: rdb},
	}
	health.Ready(checks(rdb))
	return worker.NewConsumer(rdb, notifier.Handle, worker.DefaultOptions(name)).Run(ctx)
}

func mailer(m worker.SMTPMailer) worker.Mailer {
	if m.Addr == "" {
		return worker.LogMailer{}
	}
	return m
}

func checks(rdb *redis.Client) map[string]app.Check {
	return map[string]app.Check{"redis": redisx.Ping(rdb)}
}
