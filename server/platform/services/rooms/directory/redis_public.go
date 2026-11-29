package directory

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/redisclient"
	"github.com/redis/go-redis/v9"
)

// PublicPageCache stores disposable, short-lived public directory pages.
type PublicPageCache interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Put(ctx context.Context, key string, data []byte, ttl time.Duration) error
}

const PublicPageCacheDeadline = 25 * time.Millisecond

var ErrPublicPageCacheUnavailable = errors.New("public room cache unavailable")

// RedisPublicRoomCache uses a separate pool from live wakeups, and backs off
// after a failed request so an outage does not delay every lobby group.
type RedisPublicRoomCache struct {
	client *redis.Client
	retry  atomic.Int64
}

func NewRedisPublicRoomCache(address string) (*RedisPublicRoomCache, error) {
	client, err := redisclient.Open(address, PublicPageCacheDeadline)
	if err != nil {
		return nil, err
	}
	return &RedisPublicRoomCache{client: client}, nil
}

func (r *RedisPublicRoomCache) Get(ctx context.Context, key string) ([]byte, error) {
	if time.Now().UnixNano() < r.retry.Load() {
		return nil, ErrPublicPageCacheUnavailable
	}
	work, cancel := context.WithTimeout(ctx, PublicPageCacheDeadline)
	defer cancel()
	data, err := r.client.Get(work, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	return data, r.result(ctx, err)
}

func (r *RedisPublicRoomCache) Put(ctx context.Context, key string, data []byte, ttl time.Duration) error {
	if time.Now().UnixNano() < r.retry.Load() {
		return ErrPublicPageCacheUnavailable
	}
	work, cancel := context.WithTimeout(ctx, PublicPageCacheDeadline)
	defer cancel()
	return r.result(ctx, r.client.Set(work, key, data, ttl).Err())
}

func (r *RedisPublicRoomCache) result(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() == nil {
		r.retry.Store(time.Now().Add(time.Second).UnixNano())
	}
	return ErrPublicPageCacheUnavailable
}

func (r *RedisPublicRoomCache) Close() error { return r.client.Close() }
