package backend

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresFollowedPresenceAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	go entry.Config.Handler.(*API).RunLive(ctx)
	go worker.Config.Handler.(*API).RunLive(ctx)
	follower, otherSession := presenceTestSessions(t, ctx, store)
	friend, otherPublisher := presenceTestSessions(t, ctx, store)
	const follows = "/v1/presence/follows"
	follow := follows + "/" + friend.ID
	followerCall := func(method, path string, code int, result any) {
		t.Helper()
		roomTestRequest(t, ctx, entry, method, path, follower.AccessToken, "", code, result)
	}
	friendCall := func(method, path, body string, code int) {
		t.Helper()
		roomTestRequest(t, ctx, worker, method, path, friend.AccessToken, body, code, nil)
	}
	connectFriends := func() {
		t.Helper()
		followerCall(http.MethodPost, "/v1/social/friends/"+friend.ID+"/request", http.StatusNoContent, nil)
		friendCall(http.MethodPost, "/v1/social/friends/"+follower.ID+"/accept", "", http.StatusNoContent)
	}
	checkFollowed := func(want ...PresenceStatus) {
		t.Helper()
		var got []PresenceStatus
		followerCall(http.MethodGet, follows, http.StatusOK, &got)
		if got == nil || !slices.Equal(got, want) {
			t.Fatalf("followed presence = %+v, want %+v", got, want)
		}
	}

	followerCall(http.MethodPut, follow, http.StatusForbidden, nil)
	connectFriends()
	followerCall(http.MethodPut, follow, http.StatusNoContent, nil)
	followerCall(http.MethodPut, follow, http.StatusNoContent, nil)
	offline := PresenceStatus{AccountID: friend.ID}
	checkFollowed(offline)
	var separate []PresenceStatus
	roomTestRequest(t, ctx, worker, http.MethodGet, follows, otherSession.AccessToken, "", http.StatusOK, &separate)
	if len(separate) != 0 {
		t.Fatalf("another login inherited the followed set: %+v", separate)
	}
	stream := openPresenceStream(t, ctx, entry, follower)
	var baseline presenceBaseline
	readPresenceEvent(t, stream, "presence_snapshot", &baseline)
	if !slices.Equal(baseline.Accounts, []PresenceStatus{offline}) {
		t.Fatalf("baseline = %+v, want offline followed friend", baseline)
	}
	upsert := func(want PresenceStatus) {
		t.Helper()
		var change presenceDelta
		readPresenceEvent(t, stream, "presence_delta", &change)
		if !slices.Equal(change.Upsert, []PresenceStatus{want}) || len(change.Remove) != 0 {
			t.Fatalf("presence delta = %+v, want upsert %+v", change, want)
		}
	}
	removed := func() {
		t.Helper()
		var change presenceDelta
		readPresenceEvent(t, stream, "presence_delta", &change)
		if !slices.Equal(change.Remove, []string{friend.ID}) || len(change.Upsert) != 0 {
			t.Fatalf("visibility revocation sent account data: %+v", change)
		}
	}

	friendCall(http.MethodPut, "/v1/presence/status", `{"text":"invalid\u0000status"}`, http.StatusBadRequest)
	friendCall(http.MethodPut, "/v1/presence/status", `{"text":" 探索中 "}`, http.StatusNoContent)
	first := PresenceStatus{AccountID: friend.ID, Online: true, Text: "探索中"}
	upsert(first)
	friendCall(http.MethodPost, "/v1/presence", "", http.StatusNoContent)
	checkFollowed(first)
	roomTestRequest(t, ctx, worker, http.MethodPut, "/v1/presence/status", otherPublisher.AccessToken,
		`{"text":"钓鱼"}`, http.StatusNoContent, nil)
	upsert(PresenceStatus{AccountID: friend.ID, Online: true, Text: "钓鱼"})
	roomTestRequest(t, ctx, worker, http.MethodDelete, "/v1/sessions/current", otherPublisher.AccessToken, "", http.StatusNoContent, nil)
	upsert(first)
	// Time is maintained by the DB. No request or notification accompanies expiry.
	if _, err := store.db.ExecContext(ctx, `UPDATE account_presence SET expires_at = statement_timestamp() - INTERVAL '1 second'
		WHERE session_id = $1`, friend.SessionID); err != nil {
		t.Fatal(err)
	}
	upsert(offline)
	friendCall(http.MethodPost, "/v1/presence", "", http.StatusNoContent)
	upsert(first)
	friendCall(http.MethodDelete, "/v1/presence", "", http.StatusNoContent)
	upsert(offline)
	friendCall(http.MethodPost, "/v1/presence", "", http.StatusNoContent)
	blank := PresenceStatus{AccountID: friend.ID, Online: true}
	upsert(blank)

	followerCall(http.MethodDelete, follow, http.StatusNoContent, nil)
	removed()
	followerCall(http.MethodPut, follow, http.StatusNoContent, nil)
	upsert(blank)
	friendCall(http.MethodPost, "/v1/social/blocks/"+follower.ID, "", http.StatusNoContent)
	checkFollowed()
	removed()
	followerCall(http.MethodPut, follow, http.StatusForbidden, nil)
	friendCall(http.MethodDelete, "/v1/social/blocks/"+follower.ID, "", http.StatusNoContent)
	connectFriends()
	checkFollowed()
	followerCall(http.MethodPut, follow, http.StatusNoContent, nil)
	upsert(blank)
	friendCall(http.MethodDelete, "/v1/social/friends/"+follower.ID, "", http.StatusNoContent)
	checkFollowed()
	removed()
	connectFriends()
	checkFollowed()

	followerCall(http.MethodPut, follow, http.StatusNoContent, nil)
	upsert(blank)
	rotated, err := store.Refresh(ctx, follower.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	followerCall(http.MethodGet, follows, http.StatusUnauthorized, nil)
	newStream := openPresenceStream(t, ctx, worker, rotated)
	readPresenceEvent(t, newStream, "presence_snapshot", &baseline)
	if !slices.Equal(baseline.Accounts, []PresenceStatus{blank}) {
		t.Fatalf("refresh lost or duplicated the followed set: %+v", baseline)
	}
	friendCall(http.MethodPut, "/v1/presence/status", `{"text":"刷新后"}`, http.StatusNoContent)
	assertPresenceStreamClosed(t, stream)
	stream = newStream
	upsert(PresenceStatus{AccountID: friend.ID, Online: true, Text: "刷新后"})
	roomTestRequest(t, ctx, entry, http.MethodDelete, "/v1/sessions/current", rotated.AccessToken, "", http.StatusNoContent, nil)
	assertPresenceStreamClosed(t, newStream)
}

func presenceTestSessions(t *testing.T, ctx context.Context, store *Store) (Session, Session) {
	t.Helper()
	username, password := strings.ToLower(rand.Text()), rand.Text()
	if _, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Presence fixture", Password: password}, Player); err != nil {
		t.Fatal(err)
	}
	first, err := store.Login(ctx, username, password)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Login(ctx, username, password)
	if err != nil {
		t.Fatal(err)
	}
	return first, second
}

func openPresenceStream(t *testing.T, ctx context.Context, server *httptest.Server, user Session) *bufio.Reader {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/v1/presence/live", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+user.AccessToken)
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("presence stream returned HTTP %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	return bufio.NewReader(resp.Body)
}

func readPresenceEvent(t *testing.T, stream *bufio.Reader, want string, output any) {
	t.Helper()
	var event string
	for {
		line, err := stream.ReadString('\n')
		if err != nil {
			t.Fatalf("reading %s from presence SSE: %v", want, err)
		}
		value := strings.TrimSpace(line)
		if name, ok := strings.CutPrefix(value, "event: "); ok {
			event = name
		}
		if data, ok := strings.CutPrefix(value, "data: "); ok {
			if err := json.Unmarshal([]byte(data), output); err != nil || event != want {
				t.Fatalf("wanted SSE %s, got %s : %s (%v)", want, event, data, err)
			}
			return
		}
	}
}

func assertPresenceStreamClosed(t *testing.T, stream *bufio.Reader) {
	t.Helper()
	for {
		line, err := stream.ReadString('\n')
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil || strings.HasPrefix(line, "data:") {
			t.Fatalf("revoked stream should close cleanly without additional payload: %q %v", line, err)
		}
	}
}
