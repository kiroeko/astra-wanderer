package game

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

const (
	dungeonRetryPending  = "pending"
	dungeonRetryApplied  = "applied"
	dungeonRetryRefunded = "refunded"
)

var (
	errDungeonRetryClosed = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_retry_closed",
		Message: "the dungeon attempt is not available for retry"}
	errDungeonRetryTaken = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_retry_taken",
		Message: "another player already confirmed this retry"}
	errDungeonRetryCost = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_retry_cost_missing",
		Message: "the player lacks the item required to retry"}
)

type DungeonRunView struct {
	combat.DungeonProgress
	Retry *assets.ItemStack `json:"retry,omitempty"`
}

type DungeonRetryReceipt struct {
	combat.DungeonRetryDecision
	Cost  assets.ItemStack `json:"cost"`
	State string           `json:"state"`
}

type dungeonRetryRecord struct {
	DungeonRetryReceipt
	room, epoch, character string
}

func dungeonProgress(actor netcode.ActorState) *combat.DungeonProgress {
	var formation combat.FormationProgress
	if json.Unmarshal(actor.SeatData, &formation) != nil {
		return nil
	}
	return formation.Dungeon
}

func (s *Service) dungeonRunView(ctx context.Context, actor netcode.ActorState, character string,
	rule *DungeonRule) (*DungeonRunView, error) {
	progress := dungeonProgress(actor)
	if progress == nil {
		return nil, nil
	}
	view := &DungeonRunView{DungeonProgress: *progress}
	if rule.Retry == nil || progress.Phase != combat.DungeonFailed || progress.Attempt > uint32(rule.Retry.Attempts) {
		return view, nil
	}
	quantity, err := assets.ReadItemQuantity(ctx, s.Store.DB(), character, rule.Retry.Cost.Key)
	if err == nil && quantity >= rule.Retry.Cost.Quantity {
		view.Retry = &rule.Retry.Cost
	}
	return view, err
}

func (s *Service) registerDungeonRetries(routes RoomRoutes) {
	routes.ProtectRoom("PUT /v1/rooms/{room}/dungeon-retry", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		var input struct {
			Character string `json:"character_id"`
			Attempt   uint16 `json:"attempt"`
		}
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) || input.Attempt == 0 {
			return postgres.ErrInvalid
		}
		receipt, err := s.confirmDungeonRetry(r.Context(), r.PathValue("room"), caller, input.Character, uint32(input.Attempt))
		return httpjson.OK(w, receipt, err)
	})
}

func (s *Service) confirmDungeonRetry(ctx context.Context, room string, caller identity.Identity, character string,
	attempt uint32) (DungeonRetryReceipt, error) {
	if s.Exploration == nil || s.SignalRoom == nil {
		return DungeonRetryReceipt{}, postgres.ErrNotFound
	}
	var approved dungeonRetryRecord
	err := s.Exploration.WithMember(room, caller, character, func(seat ExplorationSeat) error {
		observed := seat.Observation()
		activity, found := s.activity(observed.Mode)
		if !found || activity.Dungeon == nil || activity.Dungeon.Retry == nil || !observed.HasActor || observed.Personal {
			return errDungeonRetryClosed
		}
		rule := activity.Dungeon.Retry
		epoch := epochKey(seat.AuthorityEpoch())
		digest := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d/%s", room, epoch, attempt, character)))
		record := dungeonRetryRecord{room: room, epoch: epoch, character: character, DungeonRetryReceipt: DungeonRetryReceipt{
			DungeonRetryDecision: combat.DungeonRetryDecision{Attempt: attempt, ID: hex.EncodeToString(digest[:])},
			Cost:                 rule.Cost, State: dungeonRetryPending,
		}}
		progress := dungeonProgress(observed.Actor)
		open := progress != nil && progress.Phase == combat.DungeonFailed && progress.Attempt == attempt && attempt <= uint32(rule.Attempts)
		var err error
		approved, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (dungeonRetryRecord, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return dungeonRetryRecord{}, err
			}
			return approveDungeonRetry(ctx, tx, record, open)
		})
		return err
	})
	if err != nil {
		return DungeonRetryReceipt{}, err
	}
	if approved.State == dungeonRetryPending && s.sendDungeonRetry(ctx, approved) == nil {
		approved.State = dungeonRetryApplied
	}
	return approved.DungeonRetryReceipt, nil
}

func approveDungeonRetry(ctx context.Context, tx *sql.Tx, record dungeonRetryRecord, open bool) (dungeonRetryRecord, error) {
	readExisting := func() (dungeonRetryRecord, error) {
		prior, err := readDungeonRetry(ctx, tx, record.room, record.epoch, record.Attempt)
		if postgres.IsMissing(err) {
			return dungeonRetryRecord{}, errDungeonRetryClosed
		}
		if err != nil {
			return dungeonRetryRecord{}, err
		}
		if prior.character != record.character {
			return dungeonRetryRecord{}, errDungeonRetryTaken
		}
		return prior, nil
	}
	if !open {
		return readExisting()
	}
	var inserted string
	err := tx.QueryRowContext(ctx, `INSERT INTO dungeon_retries
		(room_id,room_epoch,attempt,decision_id,character_id,item_key,quantity,state,check_after)
		VALUES($1,$2,$3,$4,$5,$6,$7,'pending',statement_timestamp()+INTERVAL '3 seconds')
		ON CONFLICT(room_id,room_epoch,attempt) DO NOTHING RETURNING decision_id`,
		record.room, record.epoch, record.Attempt, record.ID, record.character, record.Cost.Key, record.Cost.Quantity).Scan(&inserted)
	if postgres.IsMissing(err) {
		return readExisting()
	}
	if err != nil {
		return dungeonRetryRecord{}, err
	}
	writer, err := assets.LockCharacterTx(ctx, tx, record.character)
	if err != nil {
		return dungeonRetryRecord{}, err
	}
	spent, err := writer.Spend(ctx, assets.GoldCurrency, "dungeon-retry", record.ID, nil, record.Cost)
	if err != nil {
		return dungeonRetryRecord{}, err
	}
	if !spent {
		return dungeonRetryRecord{}, errDungeonRetryCost
	}
	return record, nil
}

func readDungeonRetry(ctx context.Context, db worldStateReader, room, epoch string, attempt uint32) (dungeonRetryRecord, error) {
	record := dungeonRetryRecord{room: room, epoch: epoch}
	record.Attempt = attempt
	err := db.QueryRowContext(ctx, `SELECT decision_id,COALESCE(character_id,''),item_key,quantity,state FROM dungeon_retries
		WHERE room_id=$1 AND room_epoch=$2 AND attempt=$3`, room, epoch, attempt).
		Scan(&record.ID, &record.character, &record.Cost.Key, &record.Cost.Quantity, &record.State)
	return record, err
}

func (s *Service) sendDungeonRetry(ctx context.Context, record dungeonRetryRecord) error {
	data, err := json.Marshal(record.DungeonRetryDecision)
	if err != nil {
		return err
	}
	_, err = s.SignalRoom(ctx, record.room, combat.DungeonRetrySignal, data)
	return err
}

// CommitDungeonRetry is the room's publication fence for an explicit restart.
// It is called only for the reset frame, before the new state or signal reply
// can reach a client. An already refunded decision cannot start a new attempt.
func (s *Service) CommitDungeonRetry(ctx context.Context, batch netcode.RoomEvents) error {
	for _, event := range batch.Events {
		if event.Kind != combat.DungeonRetriedEvent {
			continue
		}
		var decision combat.DungeonRetryDecision
		if err := json.Unmarshal(event.ServerData, &decision); err != nil {
			return err
		}
		var applied string
		err := s.Store.DB().QueryRowContext(ctx, `UPDATE dungeon_retries SET state='applied'
			WHERE room_id=$1 AND room_epoch=$2 AND attempt=$3 AND decision_id=$4 AND state IN ('pending','applied')
			RETURNING decision_id`, batch.Room, epochKey(batch.Epoch), decision.Attempt, decision.ID).Scan(&applied)
		if postgres.IsMissing(err) {
			return postgres.ErrConflict
		}
		return err
	}
	return nil
}

// ReconcileDungeonRetries retries a committed charge whose original HTTP
// request vanished. If the temporary instance is gone, refund only charges
// that never passed the room's publication fence.
func (s *Service) ReconcileDungeonRetries(ctx context.Context) error {
	rows, err := s.Store.DB().QueryContext(ctx, `WITH due AS (
		SELECT decision_id FROM dungeon_retries WHERE state='pending' AND check_after<=statement_timestamp()
		ORDER BY check_after,decision_id LIMIT 16 FOR UPDATE SKIP LOCKED)
		UPDATE dungeon_retries r SET check_after=statement_timestamp()+INTERVAL '3 seconds'
		FROM due WHERE r.decision_id=due.decision_id
		RETURNING r.room_id,r.room_epoch,r.attempt,r.decision_id,COALESCE(r.character_id,''),r.item_key,r.quantity`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var pending []dungeonRetryRecord
	for rows.Next() {
		var record dungeonRetryRecord
		if err := rows.Scan(&record.room, &record.epoch, &record.Attempt, &record.ID, &record.character,
			&record.Cost.Key, &record.Cost.Quantity); err != nil {
			return err
		}
		pending = append(pending, record)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	var failures error
	for _, record := range pending {
		alive, err := s.ActivityRooms.ActivityAlive(ctx, record.room)
		if err == nil {
			if alive {
				err = s.sendDungeonRetry(ctx, record)
			} else {
				err = s.refundDungeonRetry(ctx, record)
			}
		}
		failures = errors.Join(failures, err)
	}
	return failures
}

func (s *Service) refundDungeonRetry(ctx context.Context, record dungeonRetryRecord) error {
	_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		var writer assets.Writer
		if record.character != "" {
			var err error
			writer, err = assets.LockCharacterTx(ctx, tx, record.character)
			if err != nil && !errors.Is(err, postgres.ErrNotFound) {
				return struct{}{}, err
			}
		}
		var state string
		err := tx.QueryRowContext(ctx, `UPDATE dungeon_retries SET state=CASE
			WHEN character_id IS NULL THEN 'void' ELSE 'refunded' END
			WHERE decision_id=$1 AND state='pending' RETURNING state`, record.ID).Scan(&state)
		if postgres.IsMissing(err) {
			return struct{}{}, nil
		}
		if err != nil || state != dungeonRetryRefunded {
			return struct{}{}, err
		}
		return struct{}{}, writer.CreditReward(ctx, assets.GoldCurrency, "dungeon-retry", record.ID+"/refund", nil, record.Cost)
	})
	return err
}
