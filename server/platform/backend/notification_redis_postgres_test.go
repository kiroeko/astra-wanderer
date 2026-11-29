package backend

import (
	"context"
	"crypto/rand"
	"os"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/livebus"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

func TestPostgresBusinessNotificationsRedisFanout(t *testing.T) {
	address := os.Getenv("ASTRA_TEST_REDIS_URL")
	if address == "" {
		t.Skip("run the PostgreSQL fixture with --redis to exercise online notification wakeups")
	}
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	entry, worker := operatorTestHost(t, entryStore, nil), operatorTestHost(t, workerStore, nil)
	channel := "notification-fixture:" + rand.Text()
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

	// The elected PostgreSQL listener can finish starting after the Redis
	// receiver acknowledges its subscription. Wait for a committed probe.
	testTopic := "notification-probe:" + rand.Text()
	ready := false
	for !ready {
		if err := markLive(ctx, entryStore.db, testTopic); err != nil {
			t.Fatal(err)
		}
		select {
		case seen := <-probe.seen:
			ready = seen == testTopic
		case <-ctx.Done():
			t.Fatal("Redis did not relay the committed probe")
		case <-time.After(25 * time.Millisecond):
		}
	}

	player := roomTestSession(t, ctx, workerStore, Player, "game")
	feed := openOnlineNotificationFeed(t, ctx, worker, player, "")
	if count, err := entryStore.BroadcastOnlineNotification(ctx, "broadcast_pubsub", []byte(`{}`)); err != nil || count != 1 {
		t.Fatalf("broadcast queued %d feeds: %v", count, err)
	}
	topic := onlineInboxTopic(player.ID)
	seen := false
	for !seen {
		select {
		case actual := <-probe.seen:
			seen = actual == topic
		case <-ctx.Done():
			t.Fatal("the receiving host did not see an online inbox Redis hint")
		}
	}
	assertOnlineNoticeKinds(t, feed.reader, "broadcast_pubsub")

	if _, err := entryStore.Inbox.SendBatch(ctx, "redis-fixture", rand.Text(), []inbox.Delivery{{
		AccountID: player.ID, Key: "durable", Kind: "durable_pubsub", Data: []byte(`{"coins":12}`),
	}}); err != nil {
		t.Fatal(err)
	}
	for durableSeen := false; !durableSeen; {
		select {
		case actual := <-probe.seen:
			durableSeen = actual == inbox.Topic(player.ID)
		case <-ctx.Done():
			t.Fatal("the receiving host did not see the durable inbox Redis hint")
		}
	}
	awaitMaintenanceInboxHint(t, feed.reader)
	durable, err := workerStore.Inbox.List(ctx, player.ID, 0, true)
	if err != nil || len(durable) != 1 || durable[0].Kind != "durable_pubsub" {
		t.Fatalf("durable revision did not refer to the committed inbox: %+v, %v", durable, err)
	}

	if err := entryBus.Publish(ctx, topic); err != nil {
		t.Fatal(err)
	}
	close(offline)
	for workerAPI.live.busConnected.Load() {
		select {
		case <-ctx.Done():
			t.Fatal("the receiving host did not switch to PostgreSQL polling")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if count, err := entryStore.SendOnlineNotifications(ctx, []inbox.Delivery{
		{AccountID: player.ID, Key: "a", Kind: "after_bus_disconnect", Data: []byte(`{}`)},
	}); err != nil || count != 1 {
		t.Fatalf("polling update queued %d feeds: %v", count, err)
	}
	assertOnlineNoticeKinds(t, feed.reader, "after_bus_disconnect")
}
