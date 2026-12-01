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

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresRealtimeStreamsSDK(t *testing.T) {
	dll := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dll == "" {
		t.Skip("use the PostgreSQL fixture's --client option to test the C# realtime stream SDK")
	}
	entry, worker := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 24*time.Second)
	defer stop()
	_, host := chatPresenceFixtureHosts(t, ctx, entry, worker)
	username, password := strings.ToLower(rand.Text()), rand.Text()
	account, err := worker.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "流客户端", Password: password}, Player)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := entry.OpenRealtimeStream(ctx, "activity", rand.Text(), RealtimeStreamOptions{Accounts: []string{account.ID}, Lifetime: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	process := exec.CommandContext(ctx, "dotnet", dll, "realtime-stream")
	stdin, err := process.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := process.StdoutPipe()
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
	if err := json.NewEncoder(stdin).Encode([]string{host.URL, username, password, stream.ID}); err != nil {
		t.Fatal(err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	output := bufio.NewScanner(stdout)
	line := func(prefix string) string {
		t.Helper()
		for output.Scan() {
			if strings.HasPrefix(output.Text(), prefix) {
				return strings.TrimPrefix(output.Text(), prefix)
			}
		}
		t.Fatalf("SDK did not report %q: %v", prefix, output.Err())
		return ""
	}
	presence := line("STREAM_READY ")
	if member, err := entry.RealtimeStreamMember(ctx, stream.ID, presence); err != nil || member.AccountID != account.ID || member.Status != "工作中" {
		t.Fatalf("C# join or status was not visible on the publishing store: %+v %v", member, err)
	}
	if err := entry.SendRealtimeStreamText(ctx, stream.ID, "position", "旅途\n消息", StreamReliable, nil); err != nil {
		t.Fatal(err)
	}
	line("STREAM_TEXT")
	if err := entry.SendRealtimeStreamBytes(ctx, stream.ID, "position", []byte{0, 255, 10, 13}, StreamLatest, []string{presence}); err != nil {
		t.Fatal(err)
	}
	line("STREAM_DONE")
	if err := process.Wait(); err != nil {
		t.Fatal(err)
	}
	if count, err := entry.RealtimeStreamCount(ctx, stream.ID, true); err != nil || count != 0 {
		t.Fatalf("C# leave kept an active membership: %d %v", count, err)
	}
}
