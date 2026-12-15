// Package redisx opens traced Redis clients.
package redisx

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/extra/redisotel/v9"
	"github.com/redis/go-redis/v9"
)

// Open parses url and returns a client. It does not require Redis to be up.
func Open(url string) (*redis.Client, error) {
	opt, err := redis.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("parse redis URL: %w", err)
	}
	opt.ContextTimeoutEnabled = true
	c := redis.NewClient(opt)
	if err := redisotel.InstrumentTracing(c); err != nil {
		return nil, fmt.Errorf("instrument redis: %w", err)
	}
	return c, nil
}

// Ping is a readiness check for c.
func Ping(c *redis.Client) func(context.Context) error {
	return func(ctx context.Context) error { return c.Ping(ctx).Err() }
}
