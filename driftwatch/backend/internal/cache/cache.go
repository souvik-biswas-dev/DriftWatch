// Package cache wraps Redis (Upstash in production) behind a tiny interface,
// with an in-memory implementation for local development and tests.
package cache

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Cache is the subset of Redis the app needs.
type Cache interface {
	Get(ctx context.Context, key string) (val string, found bool, err error)
	Set(ctx context.Context, key, val string, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
	Ping(ctx context.Context) error
	Close() error
}

// ---- Redis ---------------------------------------------------------------

type redisCache struct{ c *redis.Client }

// NewRedis connects using a redis:// or rediss:// (TLS, Upstash) URL.
func NewRedis(url string) (Cache, error) {
	opt, err := redis.ParseURL(url)
	if err != nil {
		return nil, err
	}
	opt.MaxRetries = 3
	opt.DialTimeout = 10 * time.Second
	opt.ReadTimeout = 5 * time.Second
	opt.WriteTimeout = 5 * time.Second
	return &redisCache{c: redis.NewClient(opt)}, nil
}

func (r *redisCache) Get(ctx context.Context, key string) (string, bool, error) {
	v, err := r.c.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

func (r *redisCache) Set(ctx context.Context, key, val string, ttl time.Duration) error {
	return r.c.Set(ctx, key, val, ttl).Err()
}

func (r *redisCache) Delete(ctx context.Context, key string) error { return r.c.Del(ctx, key).Err() }
func (r *redisCache) Ping(ctx context.Context) error               { return r.c.Ping(ctx).Err() }
func (r *redisCache) Close() error                                 { return r.c.Close() }

// ---- Memory --------------------------------------------------------------

type memEntry struct {
	val string
	exp time.Time
}

type memCache struct {
	mu sync.Mutex
	m  map[string]memEntry
}

// NewMemory returns a process-local cache (single instance only).
func NewMemory() Cache { return &memCache{m: map[string]memEntry{}} }

func (c *memCache) Get(_ context.Context, key string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok {
		return "", false, nil
	}
	if !e.exp.IsZero() && time.Now().After(e.exp) {
		delete(c.m, key)
		return "", false, nil
	}
	return e.val, true, nil
}

func (c *memCache) Set(_ context.Context, key, val string, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := memEntry{val: val}
	if ttl > 0 {
		e.exp = time.Now().Add(ttl)
	}
	c.m[key] = e
	return nil
}

func (c *memCache) Delete(_ context.Context, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, key)
	return nil
}

func (c *memCache) Ping(context.Context) error { return nil }
func (c *memCache) Close() error               { return nil }
