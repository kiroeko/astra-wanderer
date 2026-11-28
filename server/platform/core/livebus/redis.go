// Package livebus delivers best-effort revision hints over Redis Pub/Sub.
package livebus

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	// Matches the persisted live_topics.topic field.
	maxTopicBytes  = 200
	commandTimeout = time.Second
	heartbeatIdle  = 2 * time.Second
)

type Redis struct {
	client  *redis.Client
	channel string
}

// New validates the deployment channel and Redis TCP URL without connecting.
func New(address, channel string) (*Redis, error) {
	if !validName(channel, false) {
		return nil, errors.New("livebus: invalid Redis channel")
	}
	invalidURL := errors.New("livebus: invalid Redis URL")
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
		// Both parsers may include the original URL or part of its credentials.
		return nil, invalidURL
	}
	options.DialTimeout = commandTimeout
	options.DialerRetries = 1
	options.ReadTimeout = commandTimeout
	options.WriteTimeout = commandTimeout
	options.PoolTimeout = commandTimeout
	options.MaxRetries = -1
	options.ContextTimeoutEnabled = true
	return &Redis{client: redis.NewClient(options), channel: channel}, nil
}

func validName(value string, allowSlash bool) bool {
	if len(value) == 0 || len(value) > maxTopicBytes {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '_' || c == '-' || c == '.' || c == ':' || allowSlash && c == '/' {
			continue
		}
		return false
	}
	return true
}

// Publish sends one topic hint. A successful call does not guarantee any
// listener was connected; subscribers reconcile persisted state when joining.
func (r *Redis) Publish(ctx context.Context, topic string) error {
	if !validName(topic, true) {
		return errors.New("livebus: invalid revision topic")
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	return r.client.Publish(ctx, r.channel, topic).Err()
}

// Subscribe delivers hints to receive serially. The empty string signals a
// confirmed subscription and requests reconciliation. The caller owns retries.
func (r *Redis) Subscribe(ctx context.Context, receive func(topic string)) error {
	if receive == nil {
		return errors.New("livebus: missing subscriber callback")
	}
	sub := r.client.Subscribe(ctx)
	stop := context.AfterFunc(ctx, func() { _ = sub.Close() })
	defer func() {
		stop()
		_ = sub.Close()
	}()
	connect, cancel := context.WithTimeout(ctx, commandTimeout)
	err := sub.Subscribe(connect, r.channel)
	cancel()
	if err != nil {
		return err
	}
	ready := false
	awaitingPong := false
	for {
		wait := commandTimeout
		if ready && !awaitingPong {
			wait = heartbeatIdle
		}
		event, err := sub.ReceiveTimeout(ctx, wait)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			var timeout net.Error
			if !ready || awaitingPong || !errors.As(err, &timeout) || !timeout.Timeout() {
				return err
			}
			// An idle socket need not have failed. Send PING on the actual
			// subscription and require a reply before the shorter deadline.
			if err := sub.Ping(ctx); err != nil {
				return err
			}
			awaitingPong = true
			continue
		}
		switch message := event.(type) {
		case *redis.Subscription:
			if message.Kind != "subscribe" || message.Channel != r.channel {
				return errors.New("livebus: Redis subscription lost")
			}
			ready = true
			awaitingPong = false
			receive("")
		case *redis.Message:
			if ready && message.Channel == r.channel && validName(message.Payload, true) {
				receive(message.Payload)
			}
		case *redis.Pong:
			awaitingPong = false
		}
	}
}

func (r *Redis) Close() error { return r.client.Close() }
