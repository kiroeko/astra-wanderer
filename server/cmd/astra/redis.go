//go:build amd64 && (windows || (linux && cgo))

package main

import (
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/platform/core/livebus"
)

type redisSettings struct {
	URL     string `json:"url"`
	Channel string `json:"channel"`
}

func (r redisSettings) client() (*livebus.Redis, error) {
	if r.URL == "" {
		return nil, nil
	}
	client, err := livebus.New(r.URL, r.Channel)
	if err != nil {
		return nil, fmt.Errorf("redis: %w", err)
	}
	return client, nil
}
