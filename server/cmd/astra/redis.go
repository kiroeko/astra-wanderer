//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/platform/core/livebus"
)

type redisSettings struct {
	URL                 string `json:"url"`
	Channel             string `json:"channel"`
	PublicRoomDirectory bool   `json:"public_room_directory"`
}

func (r redisSettings) client(cluster bool) (*livebus.Redis, error) {
	if r.PublicRoomDirectory && (!cluster || r.URL == "") {
		return nil, fmt.Errorf("redis.public_room_directory requires host.cluster and redis.url")
	}
	if r.URL == "" {
		return nil, nil
	}
	client, err := livebus.New(r.URL, r.Channel)
	if err != nil {
		return nil, fmt.Errorf("redis: %w", err)
	}
	return client, nil
}
