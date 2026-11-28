//go:build windows && amd64

package main

import (
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/platform/livebus"
)

type redisSettings struct {
	URL     *string `json:"url"`
	URLEnv  *string `json:"url_env"`
	Channel string  `json:"channel"`
}

func (r redisSettings) client(lookup envLookup) (*livebus.Redis, error) {
	if err := validateSecret("redis.url", r.URL, r.URLEnv); err != nil {
		return nil, err
	}
	address, err := secretValue("redis.url", r.URL, r.URLEnv, "ASTRA_REDIS_URL", lookup)
	if err != nil || address == "" {
		return nil, err
	}
	client, err := livebus.New(address, r.Channel)
	if err != nil {
		return nil, fmt.Errorf("redis: %w", err)
	}
	return client, nil
}
