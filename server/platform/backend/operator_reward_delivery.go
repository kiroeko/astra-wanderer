package backend

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"
)

const (
	rewardDeliveryReadPermission  = "rewards.read"
	rewardDeliveryRetryPermission = "rewards.retry"
	rewardDeliveryRetryAction     = "retry_reward_delivery"
)

type rewardDelivery struct {
	ID             string     `json:"id"`
	Mode           string     `json:"mode"`
	Room           string     `json:"room_id,omitempty"`
	Tournament     string     `json:"tournament_id,omitempty"`
	State          string     `json:"state"`
	Failure        string     `json:"failure_code,omitempty"`
	Attempts       int64      `json:"attempts"`
	CountWin       bool       `json:"count_win"`
	ScoreCommitted bool       `json:"score_committed"`
	OccurredAt     time.Time  `json:"occurred_at"`
	AttemptedAt    *time.Time `json:"attempted_at,omitempty"`
	RetryAt        *time.Time `json:"retry_at,omitempty"`
}

const rewardDeliveryState = `CASE WHEN o.blocked_at IS NOT NULL THEN 'blocked'
	WHEN o.attempt_count > 0 THEN 'retrying' ELSE 'pending' END`

const rewardDeliveryProjection = `o.result_id, o.mode_key, COALESCE(r.room_id, ''), COALESCE(o.tournament_id, ''), ` + rewardDeliveryState + `,
	COALESCE(o.failure_code, ''), o.attempt_count, o.count_win, o.count_win AND r.committed_at IS NOT NULL, o.occurred_at,
	o.attempted_at, CASE WHEN o.blocked_at IS NULL THEN o.retry_at END`

func scanRewardDelivery(row rowScanner) (rewardDelivery, error) {
	var delivery rewardDelivery
	err := row.Scan(&delivery.ID, &delivery.Mode, &delivery.Room, &delivery.Tournament, &delivery.State, &delivery.Failure,
		&delivery.Attempts, &delivery.CountWin, &delivery.ScoreCommitted, &delivery.OccurredAt, &delivery.AttemptedAt, &delivery.RetryAt)
	if IsMissing(err) {
		return rewardDelivery{}, ErrNotFound
	}
	return delivery, err
}

func readRewardDelivery(ctx context.Context, db rowQuery, id string) (rewardDelivery, error) {
	return scanRewardDelivery(db.QueryRowContext(ctx, `SELECT `+rewardDeliveryProjection+` FROM reward_outbox o
		LEFT JOIN room_reward_results r ON r.id = o.result_id LEFT JOIN tournaments t ON t.id = o.tournament_id
		WHERE o.result_id = $1 AND r.committed_at IS NULL AND t.payout_completed_at IS NULL`, id))
}

func (a *API) registerRewardDeliveryRoutes() {
	const path = "/v1/admin/reward-deliveries"
	a.operator("GET "+path, rewardDeliveryReadPermission, a.listOperatorRewardDeliveries)
	a.operator("GET "+path+"/{id}", rewardDeliveryReadPermission, func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		id := r.PathValue("id")
		if !ValidKey(id, 118) || r.URL.RawQuery != "" {
			return ErrInvalid
		}
		delivery, err := readRewardDelivery(r.Context(), a.store.db, id)
		return Respond(w, delivery, err)
	})
	a.operator("POST "+path+"/{id}/retry", rewardDeliveryRetryPermission, a.retryOperatorRewardDelivery)
}

func (a *API) listOperatorRewardDeliveries(w http.ResponseWriter, r *http.Request, _ Identity) error {
	query, limit, err := keysetPageQuery(r, "mode", "state")
	if err != nil {
		return err
	}
	mode, state := query.Get("mode"), query.Get("state")
	if mode != "" && !ValidKey(mode, 64) ||
		state != "" && state != "pending" && state != "retrying" && state != "blocked" {
		return ErrInvalid
	}
	scope := "reward-deliveries:" + mode + "/" + state
	after, err := parseKeysetCursorWithLimit(scope, query.Get("after"), 118)
	if err != nil {
		return err
	}
	rows, err := a.store.db.QueryContext(r.Context(), `SELECT `+rewardDeliveryProjection+` FROM reward_outbox o
		LEFT JOIN room_reward_results r ON r.id = o.result_id LEFT JOIN tournaments t ON t.id = o.tournament_id
		WHERE o.result_id > $1 AND r.committed_at IS NULL AND t.payout_completed_at IS NULL
		AND ($2 = '' OR o.mode_key = $2) AND ($3 = '' OR (`+rewardDeliveryState+`) = $3)
		ORDER BY o.result_id LIMIT $4`, after, mode, state, limit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	page := struct {
		Deliveries []rewardDelivery `json:"deliveries"`
		Next       string           `json:"next,omitempty"`
	}{Deliveries: make([]rewardDelivery, 0, limit)}
	for rows.Next() {
		if len(page.Deliveries) == limit {
			page.Next = keysetCursor(scope, page.Deliveries[limit-1].ID)
			break
		}
		delivery, err := scanRewardDelivery(rows)
		if err != nil {
			return err
		}
		page.Deliveries = append(page.Deliveries, delivery)
	}
	return Respond(w, page, rows.Err())
}

func (a *API) retryOperatorRewardDelivery(w http.ResponseWriter, r *http.Request, actor Identity) error {
	id := r.PathValue("id")
	if !ValidKey(id, 118) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	access, ok := tokenHash(token)
	if !ok {
		return ErrUnauthorized
	}
	ctx := r.Context()
	guard := func(tx *sql.Tx) error {
		if err := lockAccounts(ctx, tx, actor.ID); err != nil {
			return err
		}
		if err := requireOperatorPermissions(ctx, tx, actor, rewardDeliveryReadPermission, rewardDeliveryRetryPermission); err != nil {
			return err
		}
		return lockAccessSession(ctx, tx, actor, access)
	}
	retry, err := recordOperatorChange(ctx, a.store, actor, rewardDeliveryRetryPermission, r.Header.Get("Idempotency-Key"),
		rewardDeliveryRetryAction, id, input.Reason, nil, func(tx *sql.Tx) (rewardDelivery, error) {
			var target string
			err := tx.QueryRowContext(ctx, `UPDATE reward_outbox o SET retry_at = statement_timestamp(), blocked_at = NULL
				WHERE result_id = $1 AND attempt_count > 0 AND NOT EXISTS (
					SELECT 1 FROM room_reward_results WHERE id = $1 AND committed_at IS NOT NULL
				) AND NOT EXISTS (
					SELECT 1 FROM tournaments WHERE id = o.tournament_id AND payout_completed_at IS NOT NULL
				) RETURNING result_id`, id).Scan(&target)
			if IsMissing(err) {
				if _, readErr := readRewardDelivery(ctx, tx, id); readErr != nil {
					return rewardDelivery{}, readErr
				}
				return rewardDelivery{}, ErrConflict
			}
			if err != nil {
				return rewardDelivery{}, err
			}
			return readRewardDelivery(ctx, tx, target)
		}, guard)
	if err == nil && a.rewards != nil {
		a.rewards.signal()
	}
	return Respond(w, retry, err)
}
