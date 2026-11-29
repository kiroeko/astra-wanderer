package backend

import (
	"bufio"
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

type chatPresenceFixtureMember struct {
	ID          string `json:"id"`
	AccountID   string `json:"account_id"`
	DisplayName string `json:"display_name"`
	SessionID   string `json:"session_id"`
}

type chatPresenceFixtureSnapshot struct {
	Self    chatPresenceFixtureMember   `json:"self"`
	Members []chatPresenceFixtureMember `json:"members"`
}

type chatPresenceFixtureDelta struct {
	Joins  []chatPresenceFixtureMember `json:"joins"`
	Leaves []chatPresenceFixtureMember `json:"leaves"`
}

type chatPresenceFixtureStream struct {
	body   io.ReadCloser
	reader *bufio.Reader
}

func TestPostgresChatPresenceDirectAcrossHosts(t *testing.T) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 28*time.Second)
	defer cancel()
	entry, worker := chatPresenceFixtureHosts(t, ctx, entryStore, workerStore)
	owner := roomTestSession(t, ctx, entryStore, Player, "game")
	peer, second := presenceTestSessions(t, ctx, workerStore)
	outsider := roomTestSession(t, ctx, entryStore, Player, "game")
	operator := roomTestSession(t, ctx, workerStore, Admin, "operator")
	ownerPath := chatPresenceFixturePath("direct", peer.ID)
	peerPath := chatPresenceFixturePath("direct", owner.ID)
	expect := func(host *httptest.Server, token, path string, status int) {
		t.Helper()
		roomTestRequest(t, ctx, host, http.MethodGet, path, token, "", status, nil)
	}
	expect(entry, "", ownerPath, http.StatusUnauthorized)
	expect(worker, operator.AccessToken, peerPath, http.StatusForbidden)
	expect(entry, owner.AccessToken, ownerPath, http.StatusForbidden)
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/social/friends/"+peer.ID+"/request", owner.AccessToken, "", http.StatusNoContent, nil)
	roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/social/friends/"+owner.ID+"/accept", peer.AccessToken, "", http.StatusNoContent, nil)
	expect(worker, outsider.AccessToken, peerPath, http.StatusForbidden)

	ownerStream, initial := openChatPresenceFixture(t, ctx, entry, ownerPath, owner)
	assertChatPresenceFixtureSet(t, initial.Members, initial.Self)
	oldPeer, first := openChatPresenceFixture(t, ctx, worker, peerPath, peer)
	assertChatPresenceFixtureSet(t, first.Members, initial.Self, first.Self)
	assertChatPresenceFixtureDelta(t, ownerStream.reader, []chatPresenceFixtureMember{first.Self}, nil)

	// Reconnect the same login to the same channel through the other host
	// before its first connection has disconnected.
	newPeer, replacement := openChatPresenceFixture(t, ctx, entry, peerPath, peer)
	if replacement.Self != first.Self {
		t.Fatalf("the replacement changed the same session identity: before=%+v after=%+v", first.Self, replacement.Self)
	}
	assertChatPresenceFixtureSet(t, replacement.Members, initial.Self, first.Self)
	secondStream, additional := openChatPresenceFixture(t, ctx, worker, peerPath, second)
	if additional.Self.ID == first.Self.ID || additional.Self.AccountID != first.Self.AccountID {
		t.Fatal("separate logins of one player did not produce two distinct presences")
	}
	assertChatPresenceFixtureSet(t, additional.Members, initial.Self, first.Self, additional.Self)
	assertChatPresenceFixtureDelta(t, ownerStream.reader, []chatPresenceFixtureMember{additional.Self}, nil)
	assertChatPresenceFixtureDelta(t, newPeer.reader, []chatPresenceFixtureMember{additional.Self}, nil)
	assertChatPresenceFixtureRevoked(t, oldPeer.reader)

	// Move the database clock boundary for one login. There is no chat write
	// for the live scheduler to rely on, and the other login remains visible.
	if _, err := workerStore.db.ExecContext(ctx, `UPDATE auth_sessions SET access_expires = statement_timestamp() - INTERVAL '1 second'
		WHERE id = $1`, peer.SessionID); err != nil {
		t.Fatal(err)
	}
	assertChatPresenceFixtureDelta(t, ownerStream.reader, nil, []chatPresenceFixtureMember{first.Self})
	assertChatPresenceFixtureDelta(t, secondStream.reader, nil, []chatPresenceFixtureMember{first.Self})
	assertChatPresenceFixtureRevoked(t, newPeer.reader)
	expect(worker, peer.AccessToken, peerPath, http.StatusUnauthorized)

	roomTestRequest(t, ctx, worker, http.MethodDelete, "/v1/social/friends/"+owner.ID, second.AccessToken, "", http.StatusNoContent, nil)
	assertChatPresenceFixtureRevoked(t, ownerStream.reader)
	assertChatPresenceFixtureRevoked(t, secondStream.reader)
	expect(entry, owner.AccessToken, ownerPath, http.StatusForbidden)
	expect(worker, second.AccessToken, peerPath, http.StatusForbidden)
}

func TestPostgresChatPresenceGlobalHiddenAndLeave(t *testing.T) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	entry, worker := chatPresenceFixtureHosts(t, ctx, entryStore, workerStore)
	visible := roomTestSession(t, ctx, entryStore, Player, "game")
	hidden := roomTestSession(t, ctx, workerStore, Player, "game")
	bystander := roomTestSession(t, ctx, workerStore, Player, "game")
	path := chatPresenceFixturePath("world", "global")
	roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/presence", bystander.AccessToken, "", http.StatusNoContent, nil)

	visibleStream, first := openChatPresenceFixture(t, ctx, entry, path, visible)
	assertChatPresenceFixtureSet(t, first.Members, first.Self)
	hiddenStream, secret := openChatPresenceFixture(t, ctx, worker, path+"?hidden=true", hidden)
	assertChatPresenceFixtureSet(t, secret.Members, first.Self)
	// This login was online throughout, but only now opts into the channel.
	joined, third := openChatPresenceFixture(t, ctx, worker, path, bystander)
	assertChatPresenceFixtureSet(t, third.Members, first.Self, third.Self)
	assertChatPresenceFixtureDelta(t, visibleStream.reader, []chatPresenceFixtureMember{third.Self}, nil)
	assertChatPresenceFixtureDelta(t, hiddenStream.reader, []chatPresenceFixtureMember{third.Self}, nil)
	if err := joined.body.Close(); err != nil {
		t.Fatal(err)
	}
	assertChatPresenceFixtureDelta(t, visibleStream.reader, nil, []chatPresenceFixtureMember{third.Self})
	assertChatPresenceFixtureDelta(t, hiddenStream.reader, nil, []chatPresenceFixtureMember{third.Self})
	// Leaving only the roster keeps ordinary authenticated chat usable.
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/chat/world/global", bystander.AccessToken, "", http.StatusOK, nil)

	// Model a host that stopped before its HTTP close handler could remove
	// the lease. The authenticated session still exists and has no refresher.
	hash, ok := tokenHash(bystander.AccessToken)
	if !ok {
		t.Fatal("bystander received an invalid access token")
	}
	key := chatPresenceKey{scope: "world", channel: "global"}
	if err := workerStore.joinChatPresence(ctx, key, bystander.Identity, hash, rand.Text(), "world", "", false, ""); err != nil {
		t.Fatal(err)
	}
	var restart chatPresenceFixtureDelta
	readPresenceEvent(t, visibleStream.reader, "members", &restart)
	if len(restart.Joins) != 1 || len(restart.Leaves) != 0 || restart.Joins[0].AccountID != bystander.ID || restart.Joins[0].ID == third.Self.ID {
		t.Fatalf("orphaned lease did not appear as a new membership: %+v", restart)
	}
	assertChatPresenceFixtureDelta(t, hiddenStream.reader, restart.Joins, nil)
	if _, err := workerStore.db.ExecContext(ctx, `UPDATE chat_channel_presence SET expires_at = statement_timestamp() - INTERVAL '1 second'
		WHERE channel_scope = 'world' AND channel_key = 'global' AND session_id = $1`, bystander.SessionID); err != nil {
		t.Fatal(err)
	}
	assertChatPresenceFixtureDelta(t, visibleStream.reader, nil, restart.Joins)
	assertChatPresenceFixtureDelta(t, hiddenStream.reader, nil, restart.Joins)
	if err := entryStore.Chat.PrunePresence(ctx); err != nil {
		t.Fatal(err)
	}
	var found bool
	if err := entryStore.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chat_channel_presence WHERE session_id = $1)`,
		bystander.SessionID).Scan(&found); err != nil || found {
		t.Fatalf("the abandoned channel lease was not reclaimed: found=%t err=%v", found, err)
	}
}

func TestPostgresChatPresenceGroupRevocation(t *testing.T) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 28*time.Second)
	defer cancel()
	entry, worker := chatPresenceFixtureHosts(t, ctx, entryStore, workerStore)
	owner := roomTestSession(t, ctx, entryStore, Player, "game")
	member := roomTestSession(t, ctx, workerStore, Player, "game")
	guild, err := entryStore.Guilds.Create(ctx, owner.ID, rand.Text(), true)
	if err != nil {
		t.Fatal(err)
	}
	party, err := entryStore.CreatePartyWithSettings(ctx, owner.ID, 3, PartySettings{JoinPolicy: PartyOpen})
	if err != nil {
		t.Fatal(err)
	}
	for _, group := range []struct{ scope, endpoint, key string }{
		{"guild", "/v1/guilds/", guild.ID}, {"party", "/v1/parties/", party.ID},
	} {
		t.Run(group.scope, func(t *testing.T) {
			path := chatPresenceFixturePath(group.scope, group.key)
			roomTestRequest(t, ctx, worker, http.MethodGet, path, member.AccessToken, "", http.StatusForbidden, nil)
			roomTestRequest(t, ctx, worker, http.MethodPost, group.endpoint+group.key+"/join", member.AccessToken, "", http.StatusOK, nil)
			ownerStream, visible := openChatPresenceFixture(t, ctx, entry, path, owner)
			defer ownerStream.body.Close()
			assertChatPresenceFixtureSet(t, visible.Members, visible.Self)
			memberStream, joined := openChatPresenceFixture(t, ctx, worker, path, member)
			assertChatPresenceFixtureSet(t, joined.Members, visible.Self, joined.Self)
			assertChatPresenceFixtureDelta(t, ownerStream.reader, []chatPresenceFixtureMember{joined.Self}, nil)
			roomTestRequest(t, ctx, entry, http.MethodDelete, group.endpoint+group.key+"/members/"+member.ID,
				owner.AccessToken, "", http.StatusNoContent, nil)
			roomTestRequest(t, ctx, worker, http.MethodPost, group.endpoint+group.key+"/join", member.AccessToken, "", http.StatusOK, nil)
			assertChatPresenceFixtureDelta(t, ownerStream.reader, nil, []chatPresenceFixtureMember{joined.Self})
			assertChatPresenceFixtureRevoked(t, memberStream.reader)
			reopened, returned := openChatPresenceFixture(t, ctx, worker, path, member)
			defer reopened.body.Close()
			if returned.Self.ID == joined.Self.ID {
				t.Fatal("a new membership reused the revoked channel identity")
			}
			assertChatPresenceFixtureSet(t, returned.Members, visible.Self, returned.Self)
			assertChatPresenceFixtureDelta(t, ownerStream.reader, []chatPresenceFixtureMember{returned.Self}, nil)
		})
	}
}

func chatPresenceFixtureHosts(t *testing.T, ctx context.Context, entry, worker *Store) (*httptest.Server, *httptest.Server) {
	t.Helper()
	first, second := operatorTestHost(t, entry, nil), operatorTestHost(t, worker, nil)
	go first.Config.Handler.(*API).RunLive(ctx)
	go second.Config.Handler.(*API).RunLive(ctx)
	return first, second
}

func chatPresenceFixturePath(scope, target string) string {
	return "/v1/chat/" + scope + "/" + target + "/presence/live"
}

func openChatPresenceFixture(t *testing.T, ctx context.Context, host *httptest.Server, path string, session Session) (chatPresenceFixtureStream, chatPresenceFixtureSnapshot) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, host.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+session.AccessToken)
	resp, err := host.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("channel %s returned status %d, content type %q, body: %s", path, resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	stream := chatPresenceFixtureStream{resp.Body, bufio.NewReader(resp.Body)}
	var snapshot chatPresenceFixtureSnapshot
	readPresenceEvent(t, stream.reader, "snapshot", &snapshot)
	self := snapshot.Self
	if self.ID == "" || self.ID == session.ID || self.ID == session.SessionID || self.ID == session.AccessToken ||
		self.SessionID != "" || self.AccountID != session.ID || self.DisplayName != session.DisplayName {
		t.Fatal("channel snapshot did not have a distinct, privacy-scoped self membership")
	}
	return stream, snapshot
}

func assertChatPresenceFixtureSet(t *testing.T, got []chatPresenceFixtureMember, want ...chatPresenceFixtureMember) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("member count = %d, wanted %d: %+v", len(got), len(want), got)
	}
	for _, member := range want {
		if !slices.Contains(got, member) {
			t.Fatalf("roster %+v lacked %+v", got, member)
		}
	}
}

func assertChatPresenceFixtureDelta(t *testing.T, stream *bufio.Reader, joins, leaves []chatPresenceFixtureMember) {
	t.Helper()
	var delta chatPresenceFixtureDelta
	readPresenceEvent(t, stream, "members", &delta)
	assertChatPresenceFixtureSet(t, delta.Joins, joins...)
	assertChatPresenceFixtureSet(t, delta.Leaves, leaves...)
}

func assertChatPresenceFixtureRevoked(t *testing.T, stream *bufio.Reader) {
	t.Helper()
	var payload map[string]any
	readPresenceEvent(t, stream, "revoked", &payload)
	if payload == nil || len(payload) != 0 {
		t.Fatalf("revocation exposed a payload: %+v", payload)
	}
	assertPresenceStreamClosed(t, stream)
}
