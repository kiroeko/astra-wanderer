package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

var errDungeonReturnPending = &httpapi.HTTPError{Status: http.StatusServiceUnavailable, Code: "dungeon_return_pending",
	Message: "your return to the world is still being prepared"}
var errDungeonReturnSuperseded = errors.New("the character has continued in another room")

type dungeonReturn struct {
	Source, Account, Character, Session, World, Mode, Owner string
	Landing                                                 QuestLanding
	Arrived                                                 bool
}

func (d dungeonReturn) caller() identity.Identity {
	return identity.Identity{Account: identity.Account{ID: d.Account}, SessionID: d.Session, Scope: "game"}
}

func (s *Service) readDungeonReturn(ctx context.Context, room string, caller identity.Identity, character string) (dungeonReturn, error) {
	receipt := dungeonReturn{Source: room, Account: caller.ID, Character: character, Session: caller.SessionID}
	var raw []byte
	err := s.Store.DB().QueryRowContext(ctx, `SELECT world_id,world_mode,world_owner,landing,completed_at IS NOT NULL FROM dungeon_returns
		WHERE source_room=$1 AND character_id=$2 AND account_id=$3 AND session_id=$4`,
		room, character, caller.ID, caller.SessionID).Scan(&receipt.World, &receipt.Mode, &receipt.Owner, &raw, &receipt.Arrived)
	if err == nil {
		err = json.Unmarshal(raw, &receipt.Landing)
	}
	return receipt, err
}

func (s *Service) RebindGameDeviceTx(ctx context.Context, tx *sql.Tx, account, previous, next string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE dungeon_entry_worlds SET session_id=$3
		WHERE account_id=$1 AND session_id=$2`, account, previous, next); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE dungeon_returns SET session_id=$3,next_attempt=statement_timestamp()
		WHERE account_id=$1 AND session_id=$2 AND completed_at IS NULL`, account, previous, next); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE player_world_visit_moves SET session_id=$3,grant_data=NULL,next_attempt=statement_timestamp()
		WHERE account_id=$1 AND session_id=$2 AND NOT arrived AND expires_at>statement_timestamp()`,
		account, previous, next)
	return err
}

// Commit the return before removing the seat. A different room host can
// finish an admitted return if the original authority expires.
func (s *Service) stageDungeonReturn(ctx context.Context, room string, caller identity.Identity, character string,
	save PlayerSave) (dungeonReturn, error) {
	receipt := dungeonReturn{Source: room, Account: caller.ID, Character: character, Session: caller.SessionID,
		World: save.WorldID, Mode: save.WorldMode, Owner: caller.ID}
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
			origin, err := readDungeonEntryWorld(ctx, tx, room, character, caller.ID, caller.SessionID)
			if err != nil && !postgres.IsMissing(err) {
				return struct{}{}, err
			}
			if origin.World != "" {
				prior, err := readMainWorld(ctx, tx, origin.Owner, origin.World)
				if err != nil && !postgres.IsMissing(err) {
					return struct{}{}, err
				}
				if err == nil {
					receipt.World, receipt.Mode, receipt.Owner = prior.ID, prior.Mode, origin.Owner
				}
			}
			landing, err := s.personalSafeLanding(ctx, tx, receipt.World, receipt.Owner, caller.ID)
			if err != nil {
				return struct{}{}, err
			}
			raw, err := json.Marshal(landing)
			if err != nil {
				return struct{}{}, err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO dungeon_returns
				(source_room,account_id,character_id,session_id,world_id,world_mode,world_owner,landing)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb)
				ON CONFLICT (source_room,character_id) DO UPDATE SET session_id=EXCLUDED.session_id, world_id=EXCLUDED.world_id,
					world_mode=EXCLUDED.world_mode,world_owner=EXCLUDED.world_owner,landing=EXCLUDED.landing,
					target_room='',next_attempt=statement_timestamp(),completed_at=NULL
				WHERE dungeon_returns.session_id<>EXCLUDED.session_id`,
				receipt.Source, receipt.Account, receipt.Character, receipt.Session, receipt.World, receipt.Mode, receipt.Owner, raw)
			return struct{}{}, err
		})
		return err
	})
	if err != nil {
		return receipt, err
	}
	return s.readDungeonReturn(ctx, room, caller, character)
}

func (s *Service) resumeDungeonReturn(ctx context.Context, receipt dungeonReturn) (admission.Grant, error) {
	caller := receipt.caller()
	if err := s.ActivityRooms.LeaveActivity(ctx, receipt.Source, caller, receipt.Character); err != nil {
		return admission.Grant{}, err
	}
	held, err := s.ActivityRooms.CharacterRoom(ctx, receipt.Character)
	if err != nil && !dungeonRoomMissing(err) {
		return admission.Grant{}, err
	}
	if held.ID == receipt.Source {
		return admission.Grant{}, errDungeonReturnPending
	}
	if held.ID != "" && (!held.Personal || held.Owner != receipt.Owner || held.WorldID != receipt.World || held.Mode != receipt.Landing.Mode) {
		// The player already resumed somewhere else. A delayed return must
		// never move them out of a newer activity or a different saved map.
		return admission.Grant{}, errors.Join(errDungeonReturnSuperseded, identity.ErrForbidden)
	}
	grant, err := s.admitDungeonReturn(ctx, receipt, held.ID != "")
	if receipt.Owner != caller.ID && dungeonReturnFallsBack(err) && held.ID == "" {
		current, locate := s.ActivityRooms.CharacterRoom(ctx, receipt.Character)
		if locate != nil && !dungeonRoomMissing(locate) {
			return admission.Grant{}, locate
		}
		if current.ID != "" {
			if current.WorldID != receipt.World || current.Mode != receipt.Landing.Mode {
				return admission.Grant{}, errors.Join(errDungeonReturnSuperseded, identity.ErrForbidden)
			}
			grant, err = s.admitDungeonReturn(ctx, receipt, true)
		} else {
			receipt, err = s.redirectDungeonReturn(ctx, receipt)
			if err != nil {
				return admission.Grant{}, err
			}
			grant, err = s.admitDungeonReturn(ctx, receipt, false)
		}
	}
	if err != nil {
		return admission.Grant{}, err
	}
	return grant, s.recordDungeonReturnTicket(ctx, receipt, grant.Room.ID)
}

func (s *Service) recordDungeonReturnTicket(ctx context.Context, receipt dungeonReturn, room string) error {
	result, err := s.Store.DB().ExecContext(ctx, `UPDATE dungeon_returns SET target_room=$4,next_attempt=NULL
		WHERE source_room=$1 AND character_id=$2 AND session_id=$3`, receipt.Source, receipt.Character, receipt.Session, room)
	return postgres.ChangedRevision(result, err)
}

func (s *Service) admitDungeonReturn(ctx context.Context, receipt dungeonReturn, held bool) (admission.Grant, error) {
	caller := receipt.caller()
	if receipt.Owner != caller.ID && !held {
		if err := admission.RequireOwnerForContinuingVisit(ctx, s.Store.DB(), receipt.World, receipt.Owner); err != nil {
			return admission.Grant{}, err
		}
		_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if err := identity.LockGameSession(ctx, tx, caller); err != nil {
				return struct{}{}, err
			}
			prior, err := readDungeonEntryWorld(ctx, tx, receipt.Source, receipt.Character, receipt.Account, receipt.Session)
			if err != nil {
				return struct{}{}, err
			}
			return struct{}{}, admission.ReauthorizeActivityVisitTx(ctx, tx, prior, receipt.Character, caller.ID, caller.SessionID)
		})
		if err != nil {
			return admission.Grant{}, err
		}
	}
	if receipt.Owner != caller.ID {
		return s.ResumeVisitAt(ctx, caller, receipt.Character, receipt.World, receipt.Landing.Mode, receipt.Landing.Position)
	}
	return s.VisitSavedWorldAt(ctx, caller, receipt.Character, receipt.World, receipt.Landing.Mode, receipt.Landing.Position)
}

func (s *Service) redirectDungeonReturn(ctx context.Context, receipt dungeonReturn) (dungeonReturn, error) {
	save, err := readPlayerSave(ctx, s.Store.DB(), receipt.Account)
	if err != nil {
		return dungeonReturn{}, err
	}
	landing, err := s.personalSafeLanding(ctx, s.Store.DB(), save.WorldID, receipt.Account, receipt.Account)
	if err != nil {
		return dungeonReturn{}, err
	}
	raw, err := json.Marshal(landing)
	if err != nil {
		return dungeonReturn{}, err
	}
	_, err = s.Store.DB().ExecContext(ctx, `UPDATE dungeon_returns SET world_id=$4,world_mode=$5,world_owner=account_id,landing=$6::jsonb
		WHERE source_room=$1 AND character_id=$2 AND session_id=$3 AND completed_at IS NULL AND world_id=$7`,
		receipt.Source, receipt.Character, receipt.Session, save.WorldID, save.WorldMode, raw, receipt.World)
	if err != nil {
		return dungeonReturn{}, err
	}
	return s.readDungeonReturn(ctx, receipt.Source, receipt.caller(), receipt.Character)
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
			if _, err := s.resumeDungeonReturn(work, receipt); errors.Is(err, errDungeonReturnSuperseded) {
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
		RETURNING d.source_room,d.account_id,d.character_id,d.session_id,d.world_id,d.world_mode,d.world_owner,d.landing`, node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var receipts []dungeonReturn
	for rows.Next() {
		var receipt dungeonReturn
		var raw []byte
		if err := rows.Scan(&receipt.Source, &receipt.Account, &receipt.Character, &receipt.Session, &receipt.World, &receipt.Mode, &receipt.Owner, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &receipt.Landing); err != nil {
			return nil, err
		}
		receipts = append(receipts, receipt)
	}
	return receipts, rows.Err()
}

func (s *Service) PruneDungeonReturns(ctx context.Context) error {
	_, err := s.Store.DB().ExecContext(ctx, `WITH expired AS (
		DELETE FROM dungeon_returns d WHERE
		d.created_at<statement_timestamp()-INTERVAL '1 day' OR NOT EXISTS (
			SELECT 1 FROM auth_sessions a WHERE a.id=d.session_id AND a.account_id=d.account_id
				AND a.revoked_at IS NULL AND NOT a.room_access_revoked AND a.refresh_expires>statement_timestamp())
	) DELETE FROM dungeon_entry_worlds e WHERE e.created_at<statement_timestamp()-INTERVAL '1 day'
		AND NOT EXISTS (SELECT 1 FROM hosted_rooms r WHERE r.id=e.activity_room)
		AND NOT EXISTS (SELECT 1 FROM dungeon_returns d WHERE d.source_room=e.activity_room AND d.character_id=e.character_id)`)
	return err
}
