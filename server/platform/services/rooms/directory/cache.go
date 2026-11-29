package directory

import (
	"context"
	"errors"
	"time"
)

// PublicPageCache stores disposable, short-lived public directory pages.
type PublicPageCache interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Put(ctx context.Context, key string, data []byte, ttl time.Duration) error
}

const PublicPageCacheDeadline = 25 * time.Millisecond

var ErrPublicPageCacheUnavailable = errors.New("public room cache unavailable")
