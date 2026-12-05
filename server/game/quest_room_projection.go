package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

var errQuestRoomClosing = &httpapi.HTTPError{Status: http.StatusConflict, Code: "quest_room_closing",
	Message: "the previous quest scene is still closing"}

type questRoomProjection struct {
	room, account string
	generation    int64
	activity      []byte
	retire        bool
}

func saveQuestRoomProjection(ctx context.Context, tx *sql.Tx, member RoomObservation, account string,
	policy combat.ActivityPolicy, retire bool, landing *netcode.SpatialPosition) (questRoomProjection, error) {
	if !retire && policy.Revision == 0 {
		return questRoomProjection{}, nil
	}
	var activity []byte
	if !retire {
		seat := member.Actor.ControlledBy
		if seat == 0 {
			seat = member.Actor.ID
		}
		var err error
		activity, err = json.Marshal(combat.ActivityUpdate{Seat: seat, Policy: policy, Landing: landing})
		if err != nil {
			return questRoomProjection{}, err
		}
	}
	projection := questRoomProjection{room: member.ID, account: account}
	err := tx.QueryRowContext(ctx, `INSERT INTO player_quest_room_projections (room_id, account_id, activity, retire)
		VALUES ($1, $2, $3::jsonb, $4) ON CONFLICT (room_id, account_id) DO UPDATE SET
			generation=EXCLUDED.generation, retire=player_quest_room_projections.retire OR EXCLUDED.retire,
			activity=CASE WHEN player_quest_room_projections.retire THEN NULL ELSE EXCLUDED.activity END,
			applied_host=NULL, updated_at=clock_timestamp(), retry_after=clock_timestamp()
		RETURNING generation, activity, retire`, member.ID, account, activity, retire).
		Scan(&projection.generation, &projection.activity, &projection.retire)
	return projection, err
}

func (s *Service) checkQuestRoomAdmission(ctx context.Context, room, account string) error {
	var retiring bool
	err := s.Store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM player_quest_room_projections
		WHERE room_id=$1 AND account_id=$2 AND retire)`, room, account).Scan(&retiring)
	if err == nil && retiring {
		return errQuestRoomClosing
	}
	return err
}

func (s *Service) applyQuestRoomProjection(ctx context.Context, projection questRoomProjection) error {
	if projection.retire {
		if s.CloseQuestRoom == nil {
			return nil
		}
		if err := s.CloseQuestRoom(ctx, projection.room, projection.account); err != nil &&
			!errors.Is(err, postgres.ErrNotFound) && !errors.Is(err, netcode.ErrRoomClosed) {
			return err
		}
		if _, err := s.Store.DB().ExecContext(ctx, `UPDATE player_quests SET retry_room_id=NULL WHERE account_id=$1 AND retry_room_id=$2`,
			projection.account, projection.room); err != nil {
			return err
		}
	} else {
		if s.SignalRoom == nil {
			return nil
		}
		_, err := s.SignalRoom(ctx, projection.room, combat.ActivitySignal, projection.activity)
		// A logical seat that has left cannot consume this update. A newly
		// admitted seat gets its policy from the saved quest cursor.
		if err != nil && !errors.Is(err, netcode.ErrSignalRejected) {
			return err
		}
	}
	// Keep the desired projection after the tick acknowledges it. A different
	// host may recover a checkpoint captured before that acknowledgment.
	_, err := s.Store.DB().ExecContext(ctx, `UPDATE player_quest_room_projections SET applied_host=$4
		WHERE room_id=$1 AND account_id=$2 AND generation=$3`, projection.room, projection.account, projection.generation, s.questHost)
	return err
}

func (s *Service) pendingQuestRoomProjections(ctx context.Context, rooms []string) ([]questRoomProjection, error) {
	rows, err := s.Store.DB().QueryContext(ctx, `SELECT room_id, account_id, generation, activity, retire
		FROM player_quest_room_projections WHERE room_id=ANY($1::varchar[]) AND applied_host IS DISTINCT FROM $2
		AND retry_after<=statement_timestamp() ORDER BY retry_after, generation LIMIT 32`, rooms, s.questHost)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []questRoomProjection
	for rows.Next() {
		var projection questRoomProjection
		if err := rows.Scan(&projection.room, &projection.account, &projection.generation, &projection.activity, &projection.retire); err != nil {
			return nil, err
		}
		result = append(result, projection)
	}
	return result, rows.Err()
}

func (s *Service) reconcileQuestRooms(ctx context.Context, rooms []string) error {
	if len(rooms) == 0 {
		return nil
	}
	pending, err := s.pendingQuestRoomProjections(ctx, rooms)
	if err != nil {
		return err
	}
	var failures []error
	for _, projection := range pending {
		if ctx.Err() != nil {
			break
		}
		work, cancel := context.WithTimeout(ctx, time.Second)
		err := s.applyQuestRoomProjection(work, projection)
		cancel()
		if err == nil {
			continue
		}
		_, retryErr := s.Store.DB().ExecContext(ctx, `UPDATE player_quest_room_projections
			SET retry_after=clock_timestamp()+interval '3 seconds' WHERE room_id=$1 AND account_id=$2 AND generation=$3
			AND applied_host IS DISTINCT FROM $4`, projection.room, projection.account, projection.generation, s.questHost)
		failures = append(failures, fmt.Errorf("quest projection for room %s: %w", projection.room, errors.Join(err, retryErr)))
	}
	return errors.Join(failures...)
}

func (s *Service) pruneQuestRoomProjections(ctx context.Context, localRooms []string) error {
	// Hosted rows also cover rooms between authorities. Standalone rooms are
	// protected by the local list. The grace covers concurrent publication.
	_, err := s.Store.DB().ExecContext(ctx, `DELETE FROM player_quest_room_projections WHERE generation IN (
		SELECT p.generation FROM player_quest_room_projections p WHERE p.updated_at<statement_timestamp()-interval '1 day'
		AND p.room_id<>ALL($1::varchar[]) AND NOT EXISTS (SELECT 1 FROM hosted_rooms r WHERE r.id=p.room_id)
		ORDER BY p.updated_at, p.generation LIMIT 128 FOR UPDATE OF p SKIP LOCKED)`, localRooms)
	return err
}

// RunQuestRoomProjection repairs committed updates on the local authority.
// Database work and room signal waits stay outside the simulation tick.
func (s *Service) RunQuestRoomProjection(ctx context.Context, localRooms func() []directory.RoomView, logger *slog.Logger) {
	var nextPrune time.Time
	jobs.Periodic(ctx, time.Second, 3*time.Second, nil, func(work context.Context) {
		local := localRooms()
		rooms := make([]string, 0, len(local))
		for _, room := range local {
			rooms = append(rooms, room.ID)
		}
		if err := s.reconcileQuestRooms(work, rooms); err != nil && ctx.Err() == nil {
			logger.Warn("Quest room projections delayed", "error", err)
		}
		if now := time.Now(); !now.Before(nextPrune) && work.Err() == nil {
			nextPrune = now.Add(time.Minute)
			if err := s.pruneQuestRoomProjections(work, rooms); err != nil && ctx.Err() == nil {
				logger.Warn("Quest room projection cleanup delayed", "error", err)
			}
		}
	})
}
