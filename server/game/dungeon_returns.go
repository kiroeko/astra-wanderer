package game

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

var errDungeonReturnPending = &httpapi.HTTPError{Status: http.StatusServiceUnavailable, Code: "dungeon_return_pending",
	Message: "your return to the world is still being prepared"}

type dungeonReturn struct {
	Source, Account, Character, Session, World, Mode string
}

func (d dungeonReturn) caller() identity.Identity {
	return identity.Identity{Account: identity.Account{ID: d.Account}, SessionID: d.Session, Scope: "game"}
}

func (s *Service) readDungeonReturn(ctx context.Context, room string, caller identity.Identity, character string) (dungeonReturn, error) {
	receipt := dungeonReturn{Source: room, Account: caller.ID, Character: character, Session: caller.SessionID}
	err := s.Store.DB().QueryRowContext(ctx, `SELECT world_id,world_mode FROM dungeon_returns
		WHERE source_room=$1 AND character_id=$2 AND account_id=$3 AND session_id=$4`,
		room, character, caller.ID, caller.SessionID).Scan(&receipt.World, &receipt.Mode)
	return receipt, err
}

// Commit the return before removing the seat. A different room host can
// finish an admitted return if the original authority expires.
func (s *Service) stageDungeonReturn(ctx context.Context, room string, caller identity.Identity, character string,
	save PlayerSave) (dungeonReturn, error) {
	receipt := dungeonReturn{Source: room, Account: caller.ID, Character: character, Session: caller.SessionID,
		World: save.WorldID, Mode: save.WorldMode}
	err := s.Exploration.WithMember(room, caller, character, func(seat ExplorationSeat) error {
		observation := seat.Observation()
		activity, found := s.activity(observation.Mode)
		if observation.Personal || !found || activity.Dungeon == nil || save.ProtagonistID != character {
			return identity.ErrForbidden
		}
		_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return struct{}{}, err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO dungeon_returns
				(source_room,account_id,character_id,session_id,world_id,world_mode)
				VALUES ($1,$2,$3,$4,$5,$6)
				ON CONFLICT (source_room,character_id) DO UPDATE SET session_id=EXCLUDED.session_id,
					next_attempt=statement_timestamp(),completed_at=NULL
				WHERE dungeon_returns.session_id<>EXCLUDED.session_id`,
				receipt.Source, receipt.Account, receipt.Character, receipt.Session, receipt.World, receipt.Mode)
			return struct{}{}, err
		})
		return err
	})
	return receipt, err
}

func (s *Service) resumeDungeonReturn(ctx context.Context, receipt dungeonReturn) (admission.Grant, error) {
	caller := receipt.caller()
	if err := s.ActivityRooms.LeaveActivity(ctx, receipt.Source, caller, receipt.Character); err != nil {
		return admission.Grant{}, err
	}
	held, err := directory.New(s.Store.DB()).HeldRoom(ctx, receipt.Character)
	if err != nil && !errors.Is(err, directory.ErrNotFound) {
		return admission.Grant{}, err
	}
	if held.ID == receipt.Source {
		return admission.Grant{}, errDungeonReturnPending
	}
	if held.ID != "" && (!held.Personal || held.Owner != caller.ID || held.WorldID != receipt.World || held.Mode != receipt.Mode) {
		// The player already resumed somewhere else. A delayed return must
		// never move them out of a newer activity or a different saved map.
		return admission.Grant{}, identity.ErrForbidden
	}
	grant, err := s.OpenOwnedWorld(ctx, caller, receipt.Character, receipt.Mode)
	if err != nil {
		return admission.Grant{}, err
	}
	_, err = s.Store.DB().ExecContext(ctx, `UPDATE dungeon_returns SET completed_at=COALESCE(completed_at,statement_timestamp())
		WHERE source_room=$1 AND character_id=$2 AND session_id=$3`, receipt.Source, receipt.Character, receipt.Session)
	return grant, err
}

func (s *Service) RunDungeonReturns(ctx context.Context, node string, logger *slog.Logger) {
	jobs.Periodic(ctx, 500*time.Millisecond, 4*time.Second, nil, func(work context.Context) {
		returns, err := s.dueDungeonReturns(work, node)
		if err != nil && work.Err() == nil {
			logger.Warn("Could not read pending dungeon returns", "error", err)
		}
		for _, receipt := range returns {
			if work.Err() != nil {
				return
			}
			if _, err := s.resumeDungeonReturn(work, receipt); errors.Is(err, identity.ErrForbidden) {
				// Another valid room or a superseded session owns this seat.
				_, _ = s.Store.DB().ExecContext(work, `DELETE FROM dungeon_returns
					WHERE source_room=$1 AND character_id=$2 AND session_id=$3`, receipt.Source, receipt.Character, receipt.Session)
			} else if err != nil {
				logger.Debug("Dungeon world return deferred", "room", receipt.Source, "error", err)
			}
		}
	})
}

func (s *Service) dueDungeonReturns(ctx context.Context, node string) ([]dungeonReturn, error) {
	// A still-held source seat can only be released by its authority. Once
	// gone, any room host may use the ordinary owned-world admission path.
	rows, err := s.Store.DB().QueryContext(ctx, `WITH due AS (
		SELECT d.source_room,d.character_id FROM dungeon_returns d
		JOIN auth_sessions a ON a.id=d.session_id AND a.account_id=d.account_id
		WHERE d.completed_at IS NULL AND d.next_attempt<=statement_timestamp()
			AND a.scope='game' AND a.revoked_at IS NULL AND NOT a.room_access_revoked AND a.refresh_expires>statement_timestamp()
			AND NOT EXISTS (
				SELECT 1 FROM hosted_seats s JOIN hosted_rooms r ON r.id=s.room_id JOIN room_hosts h ON h.id=r.host_id
				WHERE s.character_id=d.character_id AND s.room_id=d.source_room
					AND h.id<>$1 AND h.lease_until>statement_timestamp())
		ORDER BY d.next_attempt,d.source_room,d.character_id LIMIT 16 FOR UPDATE OF d SKIP LOCKED
	) UPDATE dungeon_returns d SET next_attempt=statement_timestamp()+INTERVAL '2 seconds'
		FROM due WHERE (d.source_room,d.character_id)=(due.source_room,due.character_id)
		RETURNING d.source_room,d.account_id,d.character_id,d.session_id,d.world_id,d.world_mode`, node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var receipts []dungeonReturn
	for rows.Next() {
		var receipt dungeonReturn
		if err := rows.Scan(&receipt.Source, &receipt.Account, &receipt.Character, &receipt.Session, &receipt.World, &receipt.Mode); err != nil {
			return nil, err
		}
		receipts = append(receipts, receipt)
	}
	return receipts, rows.Err()
}

func (s *Service) PruneDungeonReturns(ctx context.Context) error {
	_, err := s.Store.DB().ExecContext(ctx, `DELETE FROM dungeon_returns d WHERE
		d.completed_at<statement_timestamp()-INTERVAL '1 day' OR NOT EXISTS (
			SELECT 1 FROM auth_sessions a WHERE a.id=d.session_id AND a.account_id=d.account_id
				AND a.revoked_at IS NULL AND NOT a.room_access_revoked AND a.refresh_expires>statement_timestamp())`)
	return err
}
