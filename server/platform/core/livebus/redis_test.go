package livebus

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestOfflineValidation(t *testing.T) {
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address := "redis://user:secret@" + listener.Addr().String() + "/1"
	bus, err := New(address, "astra:test.live-1")
	if err != nil {
		t.Fatal(err)
	}
	defer bus.Close()
	for _, invalid := range []string{"", "room\nsecret", "rooms*", strings.Repeat("x", 201)} {
		if err := bus.Publish(t.Context(), invalid); err == nil {
			t.Fatal("invalid topic accepted")
		}
	}
	for _, invalid := range []string{"", "inbox/*", "x\ny", strings.Repeat("x", 201)} {
		if _, err := New(address, invalid); err == nil {
			t.Fatal("invalid channel accepted")
		}
	}
	for _, invalid := range []string{
		"ftp://user:secret@host", "redis://user:secret@", "redis://user:secret@localhost:70000",
		"redis://user:secret@localhost/-2", address + "?min_idle_conns=4", address + "#secret",
		"redis://user:%secret@host",
	} {
		if _, err := New(invalid, "deployment"); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("invalid URL accepted or credentials disclosed")
		}
	}
	if err := listener.SetDeadline(time.Now().Add(80 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err == nil {
		conn.Close()
		t.Fatal("configuration or local validation dialed Redis")
	}
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatal(err)
	}
}

// Drop all incoming bytes on this subscription's real connection without
// disconnecting the socket. The publisher and other tests retain normal Redis.
type lossyConn struct {
	net.Conn
	drop *atomic.Bool
}

type dropReads struct{ enabled atomic.Bool }

func (d *dropReads) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := next(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &lossyConn{conn, &d.enabled}, nil
	}
}

func (*dropReads) ProcessHook(next redis.ProcessHook) redis.ProcessHook { return next }
func (*dropReads) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func (c *lossyConn) Read(buffer []byte) (int, error) {
	for {
		read, err := c.Conn.Read(buffer)
		if !c.drop.Load() {
			return read, err
		}
		if err != nil {
			return 0, err
		}
	}
}

func TestRedisSubscriptionRecovery(t *testing.T) {
	address := os.Getenv("ASTRA_TEST_REDIS_URL")
	if address == "" {
		t.Skip("set ASTRA_TEST_REDIS_URL to test a real Redis instance")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	channel := "astra:test:" + rand.Text()
	publisher, err := New(address, channel)
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()

	listener, err := New(address, channel)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var fault dropReads
	listener.client.AddHook(&fault)
	events := make(chan string, 16)
	start := func(ctx context.Context) <-chan error {
		stopped := make(chan error, 1)
		go func() {
			stopped <- listener.Subscribe(ctx, func(topic string) {
				select {
				case events <- topic:
				case <-ctx.Done():
				}
			})
		}()
		return stopped
	}
	expect := func(done <-chan error, want string) {
		t.Helper()
		select {
		case got := <-events:
			if got != want {
				t.Fatalf("callback %q, want %q", got, want)
			}
		case err := <-done:
			t.Fatalf("subscriber stopped before %q: %v", want, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	done := start(ctx)
	expect(done, "")
	for _, payload := range []string{"", "wrong topic", strings.Repeat("z", 201)} {
		if err := publisher.client.Publish(ctx, channel, payload).Err(); err != nil {
			t.Fatal(err)
		}
	}
	if err := publisher.client.Publish(ctx, channel+":another", "other").Err(); err != nil {
		t.Fatal(err)
	}
	const topic = "chat:direct:account_1/account.2"
	if err := publisher.Publish(ctx, topic); err != nil {
		t.Fatal(err)
	}
	expect(done, topic)
	select {
	case err := <-done:
		t.Fatalf("healthy idle connection closed: %v", err)
	case <-time.After(heartbeatIdle + commandTimeout):
	}
	fault.enabled.Store(true)
	select {
	case err := <-done:
		if err == nil || ctx.Err() != nil {
			t.Fatalf("unexpected subscription result during half-open connection: %v", err)
		}
	case <-time.After(heartbeatIdle + commandTimeout + 2*time.Second):
		t.Fatal("silent Redis connection did not trigger fallback")
	}

	if err := publisher.Publish(ctx, "missed"); err != nil {
		t.Fatal(err)
	}
	fault.enabled.Store(false)
	subContext, cancelSub := context.WithCancel(ctx)
	defer cancelSub()
	done = start(subContext)
	expect(done, "")
	if err := publisher.Publish(ctx, "rooms"); err != nil {
		t.Fatal(err)
	}
	expect(done, "rooms")
	cancelSub()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("idle cancellation: %v", err)
		}
	case <-time.After(commandTimeout):
		t.Fatal("cancellation did not interrupt Redis read")
	}
	done = start(ctx)
	expect(done, "")
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("subscriber did not report the closed client")
		}
	case <-time.After(commandTimeout):
		t.Fatal("closing the Redis client did not stop the subscription")
	}
}
