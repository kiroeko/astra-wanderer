package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
)

func TestPostgresSocialBatchRoutes(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	first, second := announcementTestAPI(t, store), announcementTestAPI(t, peer)
	player := func() Session { return roomTestSession(t, ctx, store, Player, "game") }
	actor, left, right := player(), player(), player()
	if left.ID > right.ID {
		left, right = right, left
	}
	const requests = "/v1/social/friends/requests"
	const friends = "/v1/social/friends"
	const blocks = "/v1/social/blocks"
	batch := func(host *API, user Session, method, path string, status int, targets ...string) {
		t.Helper()
		body, err := json.Marshal(SocialBatchInput{AccountIDs: targets})
		if err != nil {
			t.Fatal(err)
		}
		response := announcementTestRequest(ctx, host, user.AccessToken, method, path, "", body)
		requireAnnouncementStatus(t, response, status)
	}
	single := func(host *API, user Session, method, path string, status int) {
		t.Helper()
		requireAnnouncementStatus(t, announcementTestRequest(ctx, host, user.AccessToken, method, path, "", nil), status)
	}
	assertRequests := func(target Session, want int) {
		t.Helper()
		requestList, err := peer.FriendRequests(ctx, target.ID)
		if err != nil || len(requestList) != want {
			t.Fatalf("pending requests for %s: %+v, %v; want %d", target.ID, requestList, err, want)
		}
	}
	assertNotices := func(target Session, want int) {
		t.Helper()
		notices, err := peer.Inbox.List(ctx, target.ID, 0, true)
		if err != nil || len(notices) != want || (want > 0 && notices[0].Kind != "friend_request") {
			t.Fatalf("inbox notices for %s: %+v, %v; want %d invitations", target.ID, notices, err, want)
		}
	}
	watchEachOther := func() {
		t.Helper()
		if err := store.FollowPresence(ctx, actor.Identity, left.ID); err != nil {
			t.Fatal(err)
		}
		if err := peer.FollowPresence(ctx, left.Identity, actor.ID); err != nil {
			t.Fatal(err)
		}
	}
	assertWatches := func(want int) {
		t.Helper()
		for _, viewer := range []Session{actor, left} {
			follows, err := peer.FollowedPresence(ctx, viewer.Identity)
			if err != nil || len(follows) != want {
				t.Fatalf("watches for %s: %+v, %v; want %d", viewer.ID, follows, err, want)
			}
		}
	}
	assertFriend := func(want bool) {
		t.Helper()
		found, err := isFriend(ctx, peer.db, orderedPair(actor.ID, left.ID))
		if err != nil || found != want {
			t.Fatalf("friendship = %v, %v; want %v", found, err, want)
		}
	}

	batch(first, Session{}, http.MethodPost, requests, 401, left.ID)
	batch(first, actor, http.MethodPost, requests, 400)
	batch(first, actor, http.MethodPost, requests, 400, left.ID, actor.ID)
	batch(first, actor, http.MethodPost, requests, 400, left.ID, "bad key/with spaces")
	tooMany := make([]string, relationships.MaxBatchTargets+1)
	for index := range tooMany {
		tooMany[index] = left.ID
	}
	batch(second, actor, http.MethodPost, requests, 400, tooMany...)
	batch(first, actor, http.MethodPost, requests, 404, left.ID, rand.Text())

	single(second, right, http.MethodPost, blocks+"/"+actor.ID, 204)
	batch(first, actor, http.MethodPost, requests, 403, right.ID, left.ID)
	assertRequests(left, 0)
	assertNotices(left, 0)
	single(second, right, http.MethodDelete, blocks+"/"+actor.ID, 204)
	single(second, right, http.MethodPost, friends+"/"+actor.ID+"/request", 204)
	batch(first, actor, http.MethodPost, requests, 409, right.ID, left.ID)
	assertRequests(left, 0)
	assertRequests(right, 1)
	assertNotices(left, 0)
	single(first, actor, http.MethodDelete, friends+"/"+right.ID+"/request", 204)

	batch(first, actor, http.MethodPost, requests, 204, right.ID, left.ID, right.ID)
	batch(second, actor, http.MethodPost, requests, 409, left.ID, right.ID)
	assertRequests(left, 1)
	assertRequests(right, 1)
	assertNotices(left, 1)
	assertNotices(right, 1)
	single(second, left, http.MethodPost, friends+"/"+actor.ID+"/accept", 204)
	assertFriend(true)
	watchEachOther()
	assertWatches(1)
	batch(first, actor, http.MethodDelete, friends, 404, left.ID, rand.Text())
	assertFriend(true)
	assertWatches(1)
	batch(first, actor, http.MethodDelete, friends, 204, right.ID, left.ID)
	batch(second, actor, http.MethodDelete, friends, 204, left.ID, right.ID)
	assertFriend(false)
	assertWatches(0)
	assertRequests(right, 0)

	batch(first, actor, http.MethodPost, requests, 204, left.ID)
	single(second, left, http.MethodPost, friends+"/"+actor.ID+"/accept", 204)
	single(second, right, http.MethodPost, friends+"/"+actor.ID+"/request", 204)
	watchEachOther()
	batch(first, actor, http.MethodPost, blocks, 204, right.ID, left.ID)
	batch(second, actor, http.MethodPost, blocks, 204, left.ID, right.ID, right.ID)
	assertFriend(false)
	assertWatches(0)
	assertRequests(right, 0)
	blocked, err := peer.Blocks(ctx, actor.ID)
	if err != nil || len(blocked) != 2 {
		t.Fatalf("blocked accounts: %+v, %v; want both targets", blocked, err)
	}
	batch(first, actor, http.MethodDelete, friends, 204, left.ID, right.ID)
	single(second, left, http.MethodPost, friends+"/"+actor.ID+"/request", 403)
}

func TestPostgresSocialBatchQuotaRollback(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	player := func() Session { return roomTestSession(t, ctx, store, Player, "game") }
	actor, left, right := player(), player(), player()
	if left.ID > right.ID {
		left, right = right, left
	}
	prefix := rand.Text() + "-"
	_, err := store.db.ExecContext(ctx, `INSERT INTO accounts (id, username, display_name, password_hash)
		SELECT $1 || n, md5($1 || n), 'Quota fixture', decode('00', 'hex')
		FROM generate_series(1, 298) AS n`, prefix)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO friend_requests (id, sender_id, target_id)
		SELECT $1 || n, $2, $1 || n FROM generate_series(1, 49) AS n`, prefix, actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO account_blocks (blocker_id, target_id)
		SELECT $2, $1 || n FROM generate_series(50, 298) AS n`, prefix, actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RequestFriends(ctx, actor.ID, []string{right.ID, left.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("outbound request quota: %v", err)
	}
	assertCounts := func(wantRequests, wantBlocks, wantLeftNotices int) {
		t.Helper()
		var requests, blocks, notices int
		err := peer.db.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM friend_requests WHERE sender_id = $1),
			(SELECT COUNT(*) FROM account_blocks WHERE blocker_id = $1),
			(SELECT COUNT(*) FROM notifications WHERE account_id = $2 AND kind = 'friend_request')`,
			actor.ID, left.ID).Scan(&requests, &blocks, &notices)
		if err != nil || requests != wantRequests || blocks != wantBlocks || notices != wantLeftNotices {
			t.Fatalf("request, block and notice counts = %d, %d, %d, %v; want %d, %d, %d",
				requests, blocks, notices, err, wantRequests, wantBlocks, wantLeftNotices)
		}
	}
	assertCounts(49, 249, 0)
	if err := store.RequestFriends(ctx, actor.ID, []string{left.ID, left.ID}); err != nil {
		t.Fatal(err)
	}
	if err := peer.RequestFriends(ctx, actor.ID, []string{left.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate in-flight batch across hosts = %v", err)
	}
	assertCounts(50, 249, 1)
	if err := store.BlockAccounts(ctx, actor.ID, []string{right.ID, left.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("block account quota: %v", err)
	}
	assertCounts(50, 249, 1)
	for _, host := range []*Store{store, peer} {
		if err := host.BlockAccounts(ctx, actor.ID, []string{left.ID}); err != nil {
			t.Fatal(err)
		}
	}
	assertCounts(49, 250, 1)
}
