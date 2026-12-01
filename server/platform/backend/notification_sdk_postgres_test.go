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

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresBusinessNotificationsSDK(t *testing.T) {
	dll := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dll == "" {
		t.Skip("run the PostgreSQL fixture with --client to exercise notifications via the C# SDK")
	}
	entry, worker := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 22*time.Second)
	defer stop()
	_, host := chatPresenceFixtureHosts(t, ctx, entry, worker)
	username, password := strings.ToLower(rand.Text()), rand.Text()
	player, err := entry.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Notification fixture", Password: password}, Player)
	if err != nil {
		t.Fatal(err)
	}
	process := exec.CommandContext(ctx, "dotnet", dll, "business-notifications")
	stdout, err := process.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := process.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	process.Stderr = os.Stderr
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if process.ProcessState == nil {
			_ = process.Process.Kill()
			_ = process.Wait()
		}
	})
	if err := json.NewEncoder(stdin).Encode([]string{host.URL, username, password}); err != nil {
		t.Fatal(err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stdout)
	await := func(marker string) {
		t.Helper()
		for lines.Scan() {
			if lines.Text() == marker {
				return
			}
		}
		t.Fatalf("notification SDK did not report %s: %v", marker, lines.Err())
	}
	await("NOTICES_READY")
	if count, err := entry.Inbox.SendBatch(ctx, rand.Text(), "sdk", []inbox.Delivery{
		{AccountID: player.ID, Key: "saved", Kind: "saved_notice", Data: []byte(`{}`)},
	}); err != nil || count != 1 {
		t.Fatalf("durable notification count=%d: %v", count, err)
	}
	if count, err := entry.SendOnlineNotifications(ctx, []inbox.Delivery{
		{AccountID: player.ID, Key: "first", Kind: "arrival", Data: []byte(`{"serial":9007199254740993123456789}`)},
		{AccountID: player.ID, Key: "second", Kind: "short_notice", Data: []byte(`{}`)},
	}); err != nil || count != 1 {
		t.Fatalf("online notification subscriptions=%d: %v", count, err)
	}
	await("NOTICES_RECEIVED")
	if err := process.Wait(); err != nil {
		t.Fatal(err)
	}
	awaitNotificationSubscriptions(t, ctx, entry, player.ID, 0)
}
