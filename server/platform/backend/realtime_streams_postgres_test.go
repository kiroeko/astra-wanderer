package backend

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/streams"
)

func TestPostgresRealtimeStreamsAcrossHosts(t *testing.T) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 22*time.Second)
	defer cancel()
	entry, worker := chatPresenceFixtureHosts(t, ctx, entryStore, workerStore)
	owner := roomTestSession(t, ctx, entryStore, Player, "game")
	peer, second := presenceTestSessions(t, ctx, workerStore)
	outsider := roomTestSession(t, ctx, workerStore, Player, "game")
	operator := roomTestSession(t, ctx, workerStore, Admin, "operator")
	stream, err := entryStore.OpenRealtimeStream(ctx, "activity", rand.Text(), RealtimeStreamOptions{
		Accounts: []string{owner.ID, peer.ID}, Lifetime: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/streams/" + stream.ID
	for _, invalid := range []struct {
		token string
		code  int
	}{
		{"", http.StatusUnauthorized}, {outsider.AccessToken, http.StatusForbidden}, {operator.AccessToken, http.StatusForbidden},
	} {
		roomTestRequest(t, ctx, worker, http.MethodGet, path+"/live", invalid.token, "", invalid.code, nil)
	}
	ownerFeed, ownerSnapshot := openRealtimeTestFeed(t, ctx, entry, path+"/live", owner)
	peerFeed, peerSnapshot := openRealtimeTestFeed(t, ctx, worker, path+"/live?hidden=true", peer)
	if ownerSnapshot.Stream != stream || ownerSnapshot.Resumed || ownerSnapshot.Cursor != 0 ||
		len(peerSnapshot.Members) != 1 || peerSnapshot.Members[0] != ownerSnapshot.Self || !peerSnapshot.Self.Hidden {
		t.Fatalf("invalid private stream baseline: owner=%+v peer=%+v", ownerSnapshot, peerSnapshot)
	}
	otherFeed, otherSnapshot := openRealtimeTestFeed(t, ctx, entry, path+"/live", second)
	if otherSnapshot.Self.ID == peerSnapshot.Self.ID || otherSnapshot.Self.AccountID != peerSnapshot.Self.AccountID {
		t.Fatal("two logins did not get independent memberships")
	}
	for _, feed := range []*bufio.Reader{ownerFeed.reader, peerFeed.reader} {
		var roster realtimeStreamRoster
		readPresenceEvent(t, feed, "members", &roster)
		if len(roster.Members) != 2 || slices.Contains(roster.Members, peerSnapshot.Self) {
			t.Fatalf("hidden membership was exposed: %+v", roster)
		}
	}
	public, err := workerStore.RealtimeStreamCount(ctx, stream.ID, false)
	if err != nil || public != 2 {
		t.Fatalf("public count %d: %v", public, err)
	}
	full, err := workerStore.RealtimeStreamMembers(ctx, stream.ID, true)
	if err != nil || len(full) != 3 || !slices.Contains(full, peerSnapshot.Self) {
		t.Fatalf("trusted list lost hidden members: %+v %v", full, err)
	}
	peerPath := path + "/members/" + peerSnapshot.Self.ID
	roomTestRequest(t, ctx, entry, http.MethodPut, peerPath, second.AccessToken, `{"status":"forged","hidden":true}`, http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodPut, peerPath, peer.AccessToken, `{"status":"准备好了","hidden":true}`, http.StatusNoContent, nil)
	var changed realtimeStreamRoster
	readPresenceEvent(t, peerFeed.reader, "members", &changed)
	actual, err := entryStore.RealtimeStreamMember(ctx, stream.ID, peerSnapshot.Self.ID)
	if err != nil || actual != changed.Self || actual.Status != "准备好了" || !actual.Hidden {
		t.Fatalf("updated hidden member was lost across hosts: %+v %v", actual, err)
	}

	if err := workerStore.SendRealtimeStreamText(ctx, stream.ID, "opening", "芬芳\n海风", StreamReliable, nil); err != nil {
		t.Fatal(err)
	}
	for _, feed := range []*bufio.Reader{ownerFeed.reader, peerFeed.reader, otherFeed.reader} {
		assertRealtimeText(t, feed, 1, "opening", "芬芳\n海风")
	}
	otherStream, err := workerStore.OpenRealtimeStream(ctx, "activity", rand.Text(), RealtimeStreamOptions{Accounts: []string{owner.ID}, Lifetime: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	_, foreign := openRealtimeTestFeed(t, ctx, worker, "/v1/streams/"+otherStream.ID+"/live", owner)
	if err := entryStore.SendRealtimeStreamText(ctx, stream.ID, "foreign", "secret", StreamReliable, []string{peerSnapshot.Self.ID, foreign.Self.ID}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("foreign presence was not rejected as part of the target set: %v", err)
	}
	if err := entryStore.SendRealtimeStreamText(ctx, stream.ID, "empty", "private", StreamReliable, []string{}); err != nil {
		t.Fatal(err)
	}
	binary := make([]byte, 300)
	for i := range binary {
		binary[i] = byte(i)
	}
	if err := entryStore.SendRealtimeStreamBytes(ctx, stream.ID, "waypoint", binary, StreamReliable, []string{peerSnapshot.Self.ID}); err != nil {
		t.Fatal(err)
	}
	var payload RealtimeStreamMessage
	readPresenceEvent(t, peerFeed.reader, "message", &payload)
	if payload.Kind != "waypoint" || payload.Delivery != StreamReliable || payload.Sequence != 2 || payload.Text != nil ||
		payload.Data == nil || !slices.Equal(*payload.Data, binary) {
		t.Fatalf("wrong binary payload: %+v", payload)
	}
	if err := entryStore.SendRealtimeStreamText(ctx, stream.ID, "checkpoint", "safe", StreamReliable, nil); err != nil {
		t.Fatal(err)
	}
	// The next ordered message is the broadcast. No empty, foreign, or other
	// session's targeted frame can precede it on either reader.
	for _, feed := range []*bufio.Reader{ownerFeed.reader, peerFeed.reader, otherFeed.reader} {
		assertRealtimeText(t, feed, 3, "checkpoint", "safe")
	}

	resumePath := fmt.Sprintf("%s/live?presence=%s&after=2", path, peerSnapshot.Self.ID)
	reopened, snapshot := openRealtimeTestFeed(t, ctx, entry, resumePath, peer)
	if !snapshot.Resumed || snapshot.Cursor != 2 || snapshot.Self != actual {
		t.Fatalf("cross-host takeover lost its member or cursor: %+v", snapshot)
	}
	assertChatPresenceFixtureRevoked(t, peerFeed.reader)
	assertRealtimeText(t, reopened.reader, 3, "checkpoint", "safe")
	if err := workerStore.KickRealtimeStreamMember(ctx, stream.ID, snapshot.Self.ID); err != nil {
		t.Fatal(err)
	}
	assertChatPresenceFixtureRevoked(t, reopened.reader)
	if _, err := workerStore.RealtimeStreamMember(ctx, stream.ID, snapshot.Self.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("kicked membership was still active: %v", err)
	}
	restarted, newSeat := openRealtimeTestFeed(t, ctx, worker, resumePath+"&hidden=true", peer)
	if newSeat.Resumed || newSeat.Self.ID == snapshot.Self.ID || newSeat.Cursor != 3 {
		t.Fatalf("rejoining after kick reused old membership: %+v", newSeat)
	}
	roomTestRequest(t, ctx, entry, http.MethodDelete, path+"/members/"+newSeat.Self.ID, peer.AccessToken, "", http.StatusNoContent, nil)
	assertChatPresenceFixtureRevoked(t, restarted.reader)
	if err := workerStore.CloseRealtimeStream(ctx, stream.ID); err != nil {
		t.Fatal(err)
	}
	for _, feed := range []*bufio.Reader{ownerFeed.reader, otherFeed.reader} {
		assertChatPresenceFixtureRevoked(t, feed)
	}
	roomTestRequest(t, ctx, entry, http.MethodGet, path+"/live", owner.AccessToken, "", http.StatusNotFound, nil)
	replacement, err := entryStore.OpenRealtimeStream(ctx, stream.Kind, stream.Key, RealtimeStreamOptions{Accounts: []string{owner.ID}, Lifetime: time.Minute})
	if err != nil || replacement.ID == stream.ID {
		t.Fatalf("reopening did not fence the stream generation: %+v %v", replacement, err)
	}
}

func TestPostgresRealtimeStreamsLeaseAndRetention(t *testing.T) {
	store, other := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	user := roomTestSession(t, ctx, store, Player, "game")
	stream, err := store.OpenRealtimeStream(ctx, "activity", rand.Text(), RealtimeStreamOptions{Accounts: []string{user.ID}, Lifetime: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	access, _ := tokenHash(user.AccessToken)
	first, err := store.joinRealtimeStream(ctx, stream.ID, user.Identity, access, RealtimeStreamStatus{}, streamResume{})
	if err != nil {
		t.Fatal(err)
	}
	send := func(value string, delivery StreamDelivery) {
		t.Helper()
		if err := other.SendRealtimeStreamText(ctx, stream.ID, "timer", value, delivery, nil); err != nil {
			t.Fatal(err)
		}
	}
	send("old latest", StreamLatest)
	send("new latest", StreamLatest)
	send("expired reliable", StreamReliable)
	send("retained reliable", StreamReliable)
	if _, err := store.db.ExecContext(ctx, `UPDATE realtime_stream_messages SET expires_at = statement_timestamp() - INTERVAL '1 second'
		WHERE stream_id = $1 AND reliable AND sequence = 1`, stream.ID); err != nil {
		t.Fatal(err)
	}
	view, err := other.realtimeStreamProjection(ctx, first)
	if err != nil || view.minimumAfter != 1 || len(view.messages) != 2 || view.messages[0].Text == nil ||
		*view.messages[0].Text != "retained reliable" || view.messages[1].Text == nil || *view.messages[1].Text != "new latest" {
		t.Fatalf("wrong reliable gap or latest retention: %+v %v", view, err)
	}
	replaced, err := other.joinRealtimeStream(ctx, stream.ID, user.Identity, access, RealtimeStreamStatus{}, streamResume{Presence: first.Presence})
	if err != nil || !replaced.Resumed || replaced.Presence != first.Presence {
		t.Fatalf("readable reliable resume lost the seat: %+v %v", replaced, err)
	}
	if err := store.renewRealtimeStream(ctx, first.Lease); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("superseded lease renewed: %v", err)
	}
	view, err = store.realtimeStreamProjection(ctx, replaced)
	if err != nil || view.minimumAfter != 1 || len(view.messages) != 1 || view.messages[0].Delivery != StreamReliable {
		t.Fatalf("latest data replayed alongside reliable resume: %+v %v", view, err)
	}
	if err := store.renewRealtimeStream(ctx, replaced.Lease); err != nil {
		t.Fatalf("current lease could not renew: %v", err)
	}
	_, workerHost := chatPresenceFixtureHosts(t, ctx, store, other)
	feed, _ := openRealtimeTestFeed(t, ctx, workerHost, "/v1/streams/"+stream.ID+"/live?presence="+replaced.Presence+"&after=0", user)
	var gap realtimeStreamGap
	readPresenceEvent(t, feed.reader, "gap", &gap)
	if gap.After != 0 || gap.Cursor != 1 {
		t.Fatalf("unexpected reliable gap cursor: %+v", gap)
	}
	assertRealtimeText(t, feed.reader, 2, "timer", "retained reliable")
	_ = feed.body.Close()
	if _, err := store.db.ExecContext(ctx, `UPDATE realtime_stream_members SET expires_at = statement_timestamp() - INTERVAL '1 second'
		WHERE stream_id = $1`, stream.ID); err != nil {
		t.Fatal(err)
	}
	if count, err := other.RealtimeStreamCount(ctx, stream.ID, true); err != nil || count != 0 {
		t.Fatalf("a transport lost without cleanup remained active: %d %v", count, err)
	}
	if err := streams.Prune(ctx, other.DB()); err != nil {
		t.Fatal(err)
	}
	var found bool
	if err := other.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM realtime_stream_members WHERE stream_id = $1)`, stream.ID).
		Scan(&found); err != nil || found {
		t.Fatalf("orphaned membership was not removed: %t %v", found, err)
	}
	newSeat, err := store.joinRealtimeStream(ctx, stream.ID, user.Identity, access, RealtimeStreamStatus{}, streamResume{Presence: first.Presence})
	if err != nil || newSeat.Resumed || newSeat.Presence == first.Presence || newSeat.After != 2 {
		t.Fatalf("expired membership restored old cursor: %+v %v", newSeat, err)
	}
	roomTestRequest(t, ctx, workerHost, http.MethodDelete, "/v1/sessions/current", user.AccessToken, "", http.StatusNoContent, nil)
	if err := other.SendRealtimeStreamText(ctx, stream.ID, "after-logout", "forbidden", StreamReliable, []string{newSeat.Presence}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a revoked game login remained a valid target: %v", err)
	}
	if _, err := store.realtimeStreamProjection(ctx, newSeat); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a revoked game login could still read the stream: %v", err)
	}
}

func openRealtimeTestFeed(t *testing.T, ctx context.Context, host *httptest.Server, path string, session Session) (chatPresenceFixtureStream, realtimeStreamSnapshot) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, host.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+session.AccessToken)
	response, err := host.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("stream status %d, body %s", response.StatusCode, body)
	}
	feed := chatPresenceFixtureStream{response.Body, bufio.NewReader(response.Body)}
	var snapshot realtimeStreamSnapshot
	readPresenceEvent(t, feed.reader, "snapshot", &snapshot)
	if !validStreamID(snapshot.Self.ID) || snapshot.Self.ID == session.SessionID || snapshot.Self.AccountID != session.ID {
		t.Fatalf("invalid self membership: %+v", snapshot.Self)
	}
	return feed, snapshot
}

func assertRealtimeText(t *testing.T, feed *bufio.Reader, sequence int64, kind, text string) {
	t.Helper()
	var message RealtimeStreamMessage
	readPresenceEvent(t, feed, "message", &message)
	if message.Kind != kind || message.Delivery != StreamReliable || message.Sequence != sequence || message.Text == nil ||
		*message.Text != text || message.Data != nil {
		t.Fatalf("wrong text message: %+v", message)
	}
}
