package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type formationProjection struct {
	room, account, signal string
	revision              uint64
	payload               []byte
}

type formationProjectionStore interface {
	worldStateReader
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// Writers serialize against the save and apply any previous projection before
// staging a replacement. The revision also fences stale vitals checkpoints.
func storeFormationProjection(ctx context.Context, tx *sql.Tx, room, account string, revision uint64, signal string, command any) (formationProjection, error) {
	payload, err := json.Marshal(command)
	if err != nil || len(payload) > netcode.MaxRoomSignalBytes {
		return formationProjection{}, errors.Join(postgres.ErrInvalid, err)
	}
	if err := formations.StoreRevisionTx(ctx, tx, account, revision); err != nil {
		return formationProjection{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO player_formation_room_projections (room_id,account_id,revision,signal,payload)
		VALUES($1,$2,$3,$4,$5::jsonb) ON CONFLICT(room_id,account_id) DO UPDATE SET
		revision=EXCLUDED.revision,signal=EXCLUDED.signal,payload=EXCLUDED.payload,applied_host=NULL,updated_at=clock_timestamp()`,
		room, account, revision, signal, payload)
	return formationProjection{room: room, account: account, revision: revision, signal: signal, payload: payload}, err
}

func (s *Service) readPendingFormationProjection(ctx context.Context, db worldStateReader, room, account string) (formationProjection, error) {
	projection := formationProjection{room: room, account: account}
	err := db.QueryRowContext(ctx, `SELECT revision,signal,payload FROM player_formation_room_projections
		WHERE room_id=$1 AND account_id=$2 AND applied_host IS DISTINCT FROM $3`, room, account, s.questHost).
		Scan(&projection.revision, &projection.signal, &projection.payload)
	if postgres.IsMissing(err) {
		err = nil
	}
	return projection, err
}

func (s *Service) applyFormationProjection(ctx context.Context, db formationProjectionStore, projection formationProjection) error {
	if projection.revision == 0 {
		return nil
	}
	reply, err := s.SignalRoom(ctx, projection.room, projection.signal, projection.payload)
	// Departed seats load the saved revision on admission. A populated rejection
	// means the authority is busy and needs another attempt.
	if err != nil && !(errors.Is(err, netcode.ErrSignalRejected) && len(reply) == 0) &&
		!errors.Is(err, netcode.ErrRoomClosed) && !errors.Is(err, postgres.ErrNotFound) {
		return err
	}
	_, err = db.ExecContext(ctx, `UPDATE player_formation_room_projections SET applied_host=$4
		WHERE room_id=$1 AND account_id=$2 AND revision=$3`, projection.room, projection.account, projection.revision, s.questHost)
	return err
}

func (s *Service) syncFormationProjection(ctx context.Context, db formationProjectionStore, room, account string) error {
	projection, err := s.readPendingFormationProjection(ctx, db, room, account)
	if err != nil {
		return err
	}
	return s.applyFormationProjection(ctx, db, projection)
}

// SyncFormationBeforePassage runs under the live seat's transition guard. The
// destination must capture the committed health before copying live vitals.
func (s *Service) SyncFormationBeforePassage(ctx context.Context, room, account string) error {
	return s.syncFormationProjection(ctx, s.Store.DB(), room, account)
}

func (s *Service) pendingFormationProjections(ctx context.Context, rooms []string) ([]formationProjection, error) {
	rows, err := s.Store.DB().QueryContext(ctx, `SELECT room_id,account_id,revision,signal,payload FROM player_formation_room_projections
		WHERE room_id=ANY($1::varchar[]) AND applied_host IS DISTINCT FROM $2 ORDER BY revision LIMIT 32`, rooms, s.questHost)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []formationProjection
	for rows.Next() {
		var projection formationProjection
		if err := rows.Scan(&projection.room, &projection.account, &projection.revision, &projection.signal, &projection.payload); err != nil {
			return nil, err
		}
		pending = append(pending, projection)
	}
	return pending, rows.Err()
}

func (s *Service) RunFormationRoomProjection(ctx context.Context, localRooms func() []directory.RoomView, logger *slog.Logger) {
	var pruneAfter time.Time
	jobs.Periodic(ctx, 500*time.Millisecond, 3*time.Second, nil, func(work context.Context) {
		var rooms []string
		for _, room := range localRooms() {
			rooms = append(rooms, room.ID)
		}
		if len(rooms) > 0 {
			pending, err := s.pendingFormationProjections(work, rooms)
			if err != nil && work.Err() == nil {
				logger.Warn("Read pending formation projections", "error", err)
			}
			for _, projection := range pending {
				attempt, cancel := context.WithTimeout(work, 500*time.Millisecond)
				_ = s.applyFormationProjection(attempt, s.Store.DB(), projection)
				cancel()
			}
		}
		if now := time.Now(); !now.Before(pruneAfter) && work.Err() == nil {
			pruneAfter = now.Add(time.Minute)
			_, err := s.Store.DB().ExecContext(work, `DELETE FROM player_formation_room_projections p
				WHERE p.updated_at<statement_timestamp()-interval '1 day' AND NOT(p.room_id=ANY(COALESCE($1::varchar[],'{}')))
				AND NOT EXISTS(SELECT 1 FROM hosted_rooms r WHERE r.id=p.room_id)`, rooms)
			if err != nil && work.Err() == nil {
				logger.Warn("Clean up formation projections", "error", err)
			}
		}
	})
}
