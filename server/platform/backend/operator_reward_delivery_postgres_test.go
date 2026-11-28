package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestPostgresOperatorRewardDeliveryAcrossHosts(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	_, _, left, right := roomTestHostsWithWorker(t, ctx, store)
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	player, character := roomTestPlayer(t, ctx, store)
	now := time.Now().UTC()
	mode := "reward-retry-" + rand.Text()
	full := RoomReward{ID: "a-" + strings.Repeat("x", 75) + rand.Text(), Source: "contest", Room: rand.Text(), CountWin: true,
		Mode: mode, Epoch: 1, Tick: 1, Characters: []string{character.ID}, Gold: 1, OccurredAt: now}
	corrupt := full
	corrupt.ID = "b-" + rand.Text()
	corrupt.Tick++
	for _, result := range []RoomReward{full, corrupt} {
		if err := store.stageRoomReward(ctx, result); err != nil {
			t.Fatal(err)
		}
	}
	defer store.db.ExecContext(ctx, `DELETE FROM reward_outbox WHERE mode_key = $1`, mode)
	if _, err := store.db.ExecContext(ctx, `UPDATE reward_outbox SET payload = '{}' WHERE result_id = $1`, corrupt.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO wallets (character_id, currency_key, balance) VALUES ($1,'gold',$2)`,
		character.ID, maxWalletBalance); err != nil {
		t.Fatal(err)
	}
	if err := peer.settlePendingRewards(ctx); !errors.Is(err, errRewardAssetCapacity) || !errors.Is(err, errRewardIntentUnreadable) {
		t.Fatalf("expected capacity and integrity failures: %v", err)
	}
	const root = "/v1/admin/reward-deliveries"
	var first, second struct {
		Deliveries []rewardDelivery
		Next       string
	}
	filter := root + "?mode=" + url.QueryEscape(mode) + "&limit=1"
	roomTestRequest(t, ctx, left, http.MethodGet, filter, operator.AccessToken, "", http.StatusOK, &first)
	if len(first.Deliveries) != 1 || first.Next == "" {
		t.Fatalf("reward page should include a continuation: %+v", first)
	}
	entry := first.Deliveries[0]
	if entry.ID != full.ID || entry.Room != full.Room || entry.State != "retrying" || entry.Failure != "asset_capacity" ||
		entry.Attempts != 1 || !entry.ScoreCommitted || entry.AttemptedAt == nil || entry.RetryAt == nil {
		t.Fatalf("unexpected capacity failure detail: %+v", entry)
	}
	roomTestRequest(t, ctx, right, http.MethodGet, filter+"&after="+url.QueryEscape(first.Next), operator.AccessToken, "", http.StatusOK, &second)
	if len(second.Deliveries) != 1 || second.Deliveries[0].ID != corrupt.ID || second.Deliveries[0].State != "blocked" ||
		second.Deliveries[0].Failure != "invalid_intent" || second.Deliveries[0].RetryAt != nil {
		t.Fatalf("corrupt job was not quarantined: %+v", second)
	}
	roomTestRequest(t, ctx, right, http.MethodGet, filter+"&state=blocked&after="+url.QueryEscape(first.Next), operator.AccessToken,
		"", http.StatusBadRequest, nil)
	roomTestRequest(t, ctx, left, http.MethodGet, root+"/"+full.ID, player.AccessToken, "", http.StatusForbidden, nil)
	accountSecurityRequest(t, ctx, left, operator.AccessToken, http.MethodPost, root+"/"+full.ID+"/retry", rand.Text(),
		`{"reason":"Capacity restored"}`, http.StatusForbidden, nil)
	if _, err := store.db.ExecContext(ctx, `UPDATE wallets SET balance = balance - 1 WHERE character_id = $1 AND currency_key = 'gold'`,
		character.ID); err != nil {
		t.Fatal(err)
	}
	key := rand.Text()
	path := root + "/" + full.ID + "/retry"
	payload := `{"reason":"Capacity restored"}`
	var dispatched rewardDelivery
	accountSecurityRequest(t, ctx, left, admin.AccessToken, http.MethodPost, path, key, payload, http.StatusOK, &dispatched)
	if dispatched.ID != full.ID || dispatched.RetryAt == nil || dispatched.RetryAt.After(*entry.RetryAt) {
		t.Fatalf("retry was not brought forward: %+v", dispatched)
	}
	if err := peer.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	var replay rewardDelivery
	accountSecurityRequest(t, ctx, right, admin.AccessToken, http.MethodPost, path, key, payload, http.StatusOK, &replay)
	if replay.ID != dispatched.ID || replay.RetryAt == nil || !replay.RetryAt.Equal(*dispatched.RetryAt) {
		t.Fatalf("retry receipt changed after successful delivery: %+v", replay)
	}
	accountSecurityRequest(t, ctx, right, admin.AccessToken, http.MethodPost, path, key, `{"reason":"Changed"}`, http.StatusConflict, nil)
	roomTestRequest(t, ctx, right, http.MethodGet, root+"/"+full.ID, operator.AccessToken, "", http.StatusNotFound, nil)
	var audit, receipts, scores int
	if err := store.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM audit_log WHERE action = $1 AND target = $2),
		(SELECT COUNT(*) FROM room_reward_receipts WHERE result_id = $2),
		(SELECT wins FROM leaderboard_scores WHERE mode_key = $3 AND season_id = '' AND character_id = $4)`,
		rewardDeliveryRetryAction, full.ID, mode, character.ID).Scan(&audit, &receipts, &scores); err != nil ||
		audit != 1 || receipts != 1 || scores != 1 {
		t.Fatalf("expected one operation, one payout and one score: %d, %d, %d: %v", audit, receipts, scores, err)
	}
}
