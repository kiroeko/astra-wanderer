package backend

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/livebus"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresChatLiveSDK(t *testing.T) {
	dll := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dll == "" {
		t.Skip("run the PostgreSQL fixture with --client to exercise the C# chat SDK")
	}
	entry, worker := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	_, host := chatPresenceFixtureHosts(t, ctx, entry, worker)
	writer := roomTestSession(t, ctx, entry, Player, "game")
	username, password := strings.ToLower(rand.Text()), rand.Text()
	player, err := entry.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "SDK channel fixture", Password: password}, Player)
	if err != nil {
		t.Fatal(err)
	}
	if err := entry.RequestFriend(ctx, writer.ID, player.ID); err != nil {
		t.Fatal(err)
	}
	if err := entry.AcceptFriend(ctx, player.ID, writer.ID); err != nil {
		t.Fatal(err)
	}
	channel, err := parseChatChannel("direct", player.ID, writer.ID)
	if err != nil {
		t.Fatal(err)
	}
	process := exec.CommandContext(ctx, "dotnet", dll, "chat-delivery")
	process.Stderr = os.Stderr
	process.Stdin = strings.NewReader(encodeChatSDKInput(t, host.URL, username, password, writer.ID))
	stdout, err := process.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if process.ProcessState == nil {
			_ = process.Process.Kill()
			_ = process.Wait()
		}
	})
	lines := bufio.NewScanner(stdout)
	await := func(marker string) {
		t.Helper()
		for lines.Scan() {
			if lines.Text() == marker {
				return
			}
		}
		t.Fatalf("chat SDK did not report %s: %v", marker, lines.Err())
	}
	await("CHAT_READY")
	var offlineNotice bool
	if err := entry.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM notifications WHERE account_id = $1 AND kind = 'direct_message')`,
		writer.ID).Scan(&offlineNotice); err != nil || offlineNotice {
		t.Fatalf("temporary direct message created a durable notification: found=%v err=%v", offlineNotice, err)
	}
	if message, err := entry.sendChat(ctx, writer.Identity, channel, rand.Text(), "persistent from other host"); err != nil || message.ID == 0 {
		t.Fatalf("persistent send to SDK: id=%d %v", message.ID, err)
	}
	await("CHAT_RECEIVED")
	if err := process.Wait(); err != nil {
		t.Fatal(err)
	}
}

func encodeChatSDKInput(t *testing.T, fields ...string) string {
	t.Helper()
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded) + "\n"
}

func TestPostgresChatLiveRedisFanout(t *testing.T) {
	address := os.Getenv("ASTRA_TEST_REDIS_URL")
	if address == "" {
		t.Skip("run the PostgreSQL fixture with --redis to verify chat delivery hints")
	}
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	entry, worker := operatorTestHost(t, entryStore, nil), operatorTestHost(t, workerStore, nil)
	bus := "chat-delivery-fixture:" + rand.Text()
	entryBus, err := livebus.New(address, bus)
	if err != nil {
		t.Fatal(err)
	}
	defer entryBus.Close()
	workerBus, err := livebus.New(address, bus)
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

	testTopic := "chat-delivery-probe:" + rand.Text()
	ready := false
	for !ready {
		if err := markLive(ctx, entryStore.db, testTopic); err != nil {
			t.Fatal(err)
		}
		select {
		case seen := <-probe.seen:
			ready = seen == testTopic
		case <-ctx.Done():
			t.Fatal("Redis did not relay the committed chat wake probe")
		case <-time.After(25 * time.Millisecond):
		}
	}
	writer := roomTestSession(t, ctx, entryStore, Player, "game")
	listener := roomTestSession(t, ctx, workerStore, Player, "game")
	const path = "/v1/chat/world/global"
	_, subscription := openChatDelivery(t, ctx, entry, writer, path, chatTemporary)
	feed, _ := openChatDelivery(t, ctx, worker, listener, path, chatPersistent)
	first := requestChatDelivery(t, ctx, entry, writer, path, subscription, rand.Text(), "redis first", 200)
	topic := chatDeliveryTopic(chatChannel{scope: "world", key: "global"})
	seen := false
	for !seen {
		select {
		case actual := <-probe.seen:
			seen = actual == topic
		case <-ctx.Done():
			t.Fatal("the receiving host did not receive the PostgreSQL commit hint via Redis")
		}
	}
	if got := nextChatDelivery(t, feed.reader); got.Sequence != first.Sequence || got.Message.Body != "redis first" {
		t.Fatalf("Redis-delivered payload: %+v", got)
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
	second := requestChatDelivery(t, ctx, entry, writer, path, subscription, rand.Text(), "postgres next", 200)
	if got := nextChatDelivery(t, feed.reader); got.Sequence != first.Sequence+1 || got.Sequence != second.Sequence || got.Message.Body != "postgres next" {
		t.Fatalf("PostgreSQL polling changed payload or re-emitted the first event: %+v", got)
	}
}
