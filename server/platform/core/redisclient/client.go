package redisclient

import (
	"errors"
	"net/url"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// Open validates the address without connecting. Errors omit credential data.
func Open(address string, timeout time.Duration) (*redis.Client, error) {
	invalidURL := errors.New("invalid Redis URL")
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Hostname() == "" ||
		u.Fragment != "" || u.RawQuery != "" {
		return nil, invalidURL
	}
	if p := u.Port(); p != "" {
		port, err := strconv.ParseUint(p, 10, 16)
		if err != nil || port == 0 {
			return nil, invalidURL
		}
	}
	options, err := redis.ParseURL(address)
	if err != nil {
		return nil, invalidURL
	}
	options.DialTimeout = timeout
	options.DialerRetries = 1
	options.ReadTimeout = timeout
	options.WriteTimeout = timeout
	options.PoolTimeout = timeout
	options.MaxRetries = -1
	options.ContextTimeoutEnabled = true
	return redis.NewClient(options), nil
}
