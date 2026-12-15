package product

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/redis/go-redis/v9"

	"github.com/quangnhut/goshop/internal/product/db"
)

const (
	// cacheTimeout is short: a slow cache is worse than no cache.
	cacheTimeout = 200 * time.Millisecond
	// cacheCooldown is how long reads skip Redis after it failed. Without it, every read
	// during an outage would wait for the timeout.
	cacheCooldown = time.Second
)

var cacheRequests = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "goshop_product_cache_requests_total",
	Help: "Product cache lookups by result.",
}, []string{"result"})

// RedisCache is the Redis Cache.
type RedisCache struct {
	rdb *redis.Client
	ttl time.Duration
	// skipUntil is a Unix time in nanoseconds.
	skipUntil atomic.Int64
}

// NewRedisCache returns a RedisCache whose entries live for ttl.
func NewRedisCache(rdb *redis.Client, ttl time.Duration) *RedisCache {
	return &RedisCache{rdb: rdb, ttl: ttl}
}

// Get implements Cache.
func (c *RedisCache) Get(ctx context.Context, id uuid.UUID) (p db.Product, found bool, err error) {
	if c.coolingDown() {
		cacheRequests.WithLabelValues("skipped").Inc()
		return p, false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, cacheTimeout)
	defer cancel()
	raw, err := c.rdb.Get(ctx, key(id)).Bytes()
	if errors.Is(err, redis.Nil) {
		cacheRequests.WithLabelValues("miss").Inc()
		return p, false, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &p)
	}
	if err != nil {
		c.skipUntil.Store(time.Now().Add(cacheCooldown).UnixNano())
		cacheRequests.WithLabelValues("error").Inc()
		return p, false, fmt.Errorf("get product from cache: %w", err)
	}
	cacheRequests.WithLabelValues("hit").Inc()
	return p, true, nil
}

// Set implements Cache.
func (c *RedisCache) Set(ctx context.Context, p db.Product) error {
	if c.coolingDown() {
		return nil
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, cacheTimeout)
	defer cancel()
	return c.rdb.Set(ctx, key(p.ID), raw, c.ttl).Err()
}

// Delete implements Cache. It always tries, because a missed invalidation serves old data.
func (c *RedisCache) Delete(ctx context.Context, ids ...uuid.UUID) error {
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = key(id)
	}
	ctx, cancel := context.WithTimeout(ctx, cacheTimeout)
	defer cancel()
	return c.rdb.Del(ctx, keys...).Err()
}

func (c *RedisCache) coolingDown() bool { return time.Now().UnixNano() < c.skipUntil.Load() }

func key(id uuid.UUID) string { return "goshop:product:" + id.String() }
