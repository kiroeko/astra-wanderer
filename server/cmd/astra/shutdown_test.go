//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/hostlifecycle"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestHostShutdownPhases(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("use server/scripts/test_postgresql.py with the built native bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	observer, err := backend.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	if err := observer.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := game.Migrate(ctx, observer); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	recordDirectory := filepath.Join(work, "recordings")
	node := "shutdown-" + rand.Text()
	settings := hostSettings{Node: node, EffectJournalDirectory: filepath.Join(work, "effects")}
	config, err := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn}, "host": map[string]any{
		"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "node": node, "drain": "700ms",
		"cluster": true, "cluster_key": rand.Text() + rand.Text(), "effect_journal_directory": settings.EffectJournalDirectory, "dll": dll,
		"record_directory": recordDirectory,
	}, "gameplay": map[string]any{"special_room_modes": []string{"arena"}}})
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(work, "host.json")
	if err := os.WriteFile(configPath, config, 0600); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	var host readyHostLog
	var room roomdirectory.RoomView
	beforeCalled := make(chan struct{}, 1)
	afterCalled := make(chan struct{}, 1)
	beforeError := errors.New("reported shutdown hook failure")
	hooks := hostlifecycle.Hooks{
		BeforeShutdown: []hostlifecycle.Hook{func(ctx context.Context) error {
			response, err := shutdownHostRequest(ctx, client, http.MethodGet, host.HTTP+"/readyz", "", "")
			if err != nil {
				return fmt.Errorf("before hook cannot use the serving host: %v", err)
			}
			response.Body.Close()
			if response.StatusCode != http.StatusServiceUnavailable {
				return fmt.Errorf("before hook found host readiness HTTP %d", response.StatusCode)
			}
			var accepts, leaseActive bool
			if err := observer.DB().QueryRowContext(ctx, `SELECT accepts_rooms, lease_until > clock_timestamp()
				FROM room_hosts WHERE id = $1`, node).Scan(&accepts, &leaseActive); err != nil || accepts || !leaseActive {
				return fmt.Errorf("before hook found allocation=%t, active lease=%t: %v", accepts, leaseActive, err)
			}
			beforeCalled <- struct{}{}
			return beforeError
		}},
		AfterShutdown: []hostlifecycle.Hook{func(ctx context.Context) error {
			var hostPresent, roomPresent bool
			if err := observer.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM room_hosts WHERE id = $1),
				EXISTS (SELECT 1 FROM hosted_rooms WHERE id = $2)`, node, room.ID).Scan(&hostPresent, &roomPresent); err != nil {
				return err
			}
			if hostPresent || roomPresent {
				return errors.New("after hook ran before releasing the host and room directory records")
			}
			if response, err := shutdownHostRequest(ctx, client, http.MethodGet, host.HTTP+"/healthz", "", ""); err == nil {
				response.Body.Close()
				return errors.New("after hook ran while HTTP was still serving")
			}
			udp, err := net.ListenPacket("udp", host.UDP)
			if err != nil {
				return fmt.Errorf("after hook could not reopen original UDP port: %w", err)
			}
			if err := udp.Close(); err != nil {
				return err
			}
			journal, err := outbox.Open(settings.effectJournalPath(), map[string]outbox.Handler{
				game.GuardDropKind: func(context.Context, outbox.Message) error { return nil },
			}, time.Second, 16)
			if err != nil {
				return fmt.Errorf("after hook could not open the closed effect journal: %w", err)
			}
			if err := journal.Close(); err != nil {
				return err
			}
			afterCalled <- struct{}{}
			return nil
		}},
	}
	stop, shutdown := context.WithCancel(ctx)
	closed, completed := make(chan error, 1), make(chan struct{})
	logs := make(chan readyHostLog, 1)
	logger := slog.New(slog.NewJSONHandler(readyHostWriter{logs}, nil))
	go func() {
		defer close(completed)
		closed <- serve(stop, []string{"-config", configPath}, logger, hooks)
	}()
	defer func() {
		shutdown()
		select {
		case <-completed:
		case <-time.After(8 * time.Second):
			t.Error("host failed to stop")
		}
	}()
	select {
	case host = <-logs:
	case err := <-closed:
		t.Fatalf("host stopped during startup: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	username, password := rand.Text(), rand.Text()
	if _, err := observer.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Shutdown test", Password: password}, backend.Player); err != nil {
		t.Fatal(err)
	}
	user, err := observer.Login(ctx, username, password)
	if err != nil {
		t.Fatal(err)
	}
	response, err := shutdownHostRequest(ctx, client, http.MethodPost, host.HTTP+"/v1/rooms", user.AccessToken,
		`{"name":"Shutdown arena","mode":"arena"}`)
	if err != nil {
		t.Fatal(err)
	}
	status := response.StatusCode
	err = json.NewDecoder(response.Body).Decode(&room)
	response.Body.Close()
	if err != nil || status != http.StatusCreated || room.ID == "" {
		t.Fatalf("failed to create room for shutdown: HTTP %d, %+v, %v", status, room, err)
	}
	shutdown()
	select {
	case <-beforeCalled:
	case err := <-closed:
		t.Fatalf("host returned before its shutdown hook ran: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		response, err := shutdownHostRequest(ctx, client, http.MethodGet, host.HTTP+"/readyz", "", "")
		if err != nil {
			t.Fatalf("host did not offer a draining readiness state: %v", err)
		}
		response.Body.Close()
		if response.StatusCode == http.StatusServiceUnavailable {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	response, err = shutdownHostRequest(ctx, client, http.MethodPost, host.HTTP+"/v1/rooms", user.AccessToken,
		`{"name":"New arena","mode":"arena"}`)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusConflict || !strings.Contains(string(body), `"room_locked"`) {
		t.Fatalf("draining host admitted a new room: HTTP %d %s, %v", response.StatusCode, body, err)
	}
	select {
	case err := <-closed:
		if !errors.Is(err, beforeError) || len(afterCalled) != 1 {
			t.Fatalf("erred before hook interrupted host cleanup: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	assertHostTerminationJournal(t, recordDirectory, room.ID)
}

func assertHostTerminationJournal(t *testing.T, directory, room string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(directory, "room-"+room+"-*.jsonl"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected one shutdown journal for %s, got %v / %v", room, matches, err)
	}
	stream, err := os.Open(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	scanner := bufio.NewScanner(stream)
	var delivered, lastTick netcode.Tick
	for scanner.Scan() {
		var row struct {
			Input *netcode.TickInput
			End   *netcode.Tick
		}
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		if row.Input != nil && row.Input.Termination != nil {
			notice := row.Input.Termination
			if delivered != 0 || notice.Reason != netcode.RoomTerminationHostShutdown || notice.DeadlineTick <= row.Input.Tick {
				t.Fatalf("incorrect host termination notice: %+v", row.Input)
			}
			delivered = row.Input.Tick
		}
		if row.End != nil {
			lastTick = *row.End
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if delivered == 0 || lastTick <= delivered {
		t.Fatalf("host stopped before committing and recording the planned grace: notice=%d end=%d", delivered, lastTick)
	}
}

func shutdownHostRequest(ctx context.Context, client *http.Client, method, url, token, body string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return client.Do(request)
}

type readyHostLog struct {
	Message string `json:"msg"`
	HTTP    string `json:"http"`
	UDP     string `json:"udp"`
}

type readyHostWriter struct{ ready chan<- readyHostLog }

func (w readyHostWriter) Write(data []byte) (int, error) {
	var log readyHostLog
	if err := json.Unmarshal(data, &log); err == nil && log.Message == "Astra ready" {
		w.ready <- log
	}
	return len(data), nil
}
