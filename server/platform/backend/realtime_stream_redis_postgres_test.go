package backend

import (
	"context"
	"crypto/rand"
	"os"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/livebus"
)

type streamRedisProbe struct {
	*livebus.Redis
	offline <-chan struct{}
	seen    chan string
}

func (p streamRedisProbe) Subscribe(ctx context.Context, notify func(string)) error {
	watch, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-p.offline:
			cancel()
		case <-watch.Done():
		}
	}()
	return p.Redis.Subscribe(watch, func(topic string) {
		notify(topic)
		select {
		case p.seen <- topic:
		default:
		}
	})
}

func TestPostgresRealtimeStreamsRedisAndDatabaseFallback(t *testing.T) {
	address := os.Getenv("ASTRA_TEST_REDIS_URL")
	if address == "" {
		t.Skip("use the PostgreSQL fixture's --redis option to test streamed Redis wakeups")
	}
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	entry, worker := operatorTestHost(t, entryStore, nil), operatorTestHost(t, workerStore, nil)
	channel := "stream-fixture:" + rand.Text()
	entryBus, err := livebus.New(address, channel)
	if err != nil {
		t.Fatal(err)
	}
	defer entryBus.Close()
	workerBus, err := livebus.New(address, channel)
	if err != nil {
		t.Fatal(err)
	}
	defer workerBus.Close()
	offline := make(chan struct{})
	probe := streamRedisProbe{workerBus, offline, make(chan string, 32)}
	entryAPI, workerAPI := entry.Config.Handler.(*API), worker.Config.Handler.(*API)
	entryAPI.liveBus, workerAPI.liveBus = entryBus, probe
	go entryAPI.RunLive(ctx)
	go workerAPI.RunLive(ctx)
	awaitWake := func(want string) {
		t.Helper()
		for {
			select {
			case topic := <-probe.seen:
				if topic == want {
					return
				}
			case <-ctx.Done():
				t.Fatalf("subscribing host did not observe Redis wake %q: %v", want, ctx.Err())
			}
		}
	}
	awaitWake("")
	user := roomTestSession(t, ctx, workerStore, Player, "game")
	stream, err := entryStore.OpenRealtimeStream(ctx, "redis", rand.Text(), RealtimeStreamOptions{Accounts: []string{user.ID}, Lifetime: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	feed, snapshot := openRealtimeTestFeed(t, ctx, worker, "/v1/streams/"+stream.ID+"/live", user)
	// Observe the startup notification separately so the following event must
	// come from the actual publish and commit on the other store.
	awaitWake(streamTopic(stream.ID))
	if err := entryStore.SendRealtimeStreamText(ctx, stream.ID, "wake", "through pubsub", StreamReliable, nil); err != nil {
		t.Fatal(err)
	}
	awaitWake(streamTopic(stream.ID))
	assertRealtimeText(t, feed.reader, 1, "wake", "through pubsub")
	close(offline)
	for workerAPI.live.busConnected.Load() {
		select {
		case <-ctx.Done():
			t.Fatal("Redis subscriber did not switch to database polling")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := entryStore.SendRealtimeStreamText(ctx, stream.ID, "wake", "through database", StreamReliable, []string{snapshot.Self.ID}); err != nil {
		t.Fatal(err)
	}
	assertRealtimeText(t, feed.reader, 2, "wake", "through database")
}
