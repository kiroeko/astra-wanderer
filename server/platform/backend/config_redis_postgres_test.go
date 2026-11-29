package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/livebus"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
)

func TestPostgresConfigRedisFanout(t *testing.T) {
	address := os.Getenv("ASTRA_TEST_REDIS_URL")
	if address == "" {
		t.Skip("run the PostgreSQL fixture with --redis to exercise configuration wakeups")
	}
	entry, worker := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	operator := postgresConfigOperator(t, entry)
	player := roomTestSession(t, ctx, worker, Player, "game")
	channel := "config-fixture:" + rand.Text()
	publisher, err := livebus.New(address, channel)
	if err != nil {
		stop()
		t.Fatal(err)
	}
	subscriber, err := livebus.New(address, channel)
	if err != nil {
		stop()
		publisher.Close()
		t.Fatal(err)
	}
	defer publisher.Close()
	defer subscriber.Close()
	defer stop()
	key := rand.Text()
	probe, topic := "config-probe:"+key, configTopic(key)
	seen := make(chan string, 32)
	go entry.RunLivePublisher(ctx, publisher.Publish, nil)
	go func() {
		_ = subscriber.Subscribe(ctx, func(observed string) {
			if observed == probe || observed == topic {
				select {
				case seen <- observed:
				case <-ctx.Done():
				}
			}
		})
	}()
	for ready := false; !ready; {
		if err := markLive(ctx, entry.db, probe); err != nil {
			t.Fatal(err)
		}
		select {
		case observed := <-seen:
			ready = observed == probe
		case <-ctx.Done():
			t.Fatal("Redis did not receive the committed probe")
		case <-time.After(25 * time.Millisecond):
		}
	}
	request := rand.Text()
	input := configs.Publication{Key: key, RolloutPercent: 100, Value: json.RawMessage(`{"coins":12}`)}
	release, err := entry.configPublication.Publish(ctx, operator, request, input)
	if err != nil {
		t.Fatal(err)
	}
	for published := false; !published; {
		select {
		case observed := <-seen:
			published = observed == topic
		case <-ctx.Done():
			t.Fatal("Redis did not receive the committed configuration wake")
		}
	}
	loaded, err := worker.Configs.Read(ctx, player.ID, key)
	if err != nil || loaded.ID != release.ID {
		t.Fatalf("the receiving host could not load the committed release: %+v, %v", loaded, err)
	}
	retry, err := worker.configPublication.Publish(ctx, operator, request, input)
	if err != nil || retry.ID != release.ID {
		t.Fatalf("another host could not replay the release receipt: %+v, %v", retry, err)
	}
	versions := map[string]uint64{topic: 0}
	if err := worker.liveVersions(ctx, versions); err != nil || versions[topic] != 1 {
		t.Fatalf("release retry advanced the revision: %+v, %v", versions, err)
	}
}
