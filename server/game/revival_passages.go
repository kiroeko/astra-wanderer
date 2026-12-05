package game

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type revivalPassageDestination struct {
	Mode     string                   `json:"mode"`
	Beacon   exploration.RevivalPoint `json:"beacon"`
	Accident string                   `json:"accident,omitempty"`
}

type revivalPassage struct {
	key, source, character string
	user                   identity.Identity
	destination            revivalPassageDestination
}

func (s *Service) currentRevival(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	grant, err := s.readRevivalGrant(r.Context(), user)
	if postgres.IsMissing(err) {
		err = postgres.ErrNotFound
	}
	return httpjson.OK(w, grant, err)
}

func (s *Service) readRevivalGrant(ctx context.Context, user identity.Identity) (admission.Grant, error) {
	var data []byte
	err := s.Store.DB().QueryRowContext(ctx, `SELECT grant_data FROM player_revival_passages
		WHERE account_id=$1 AND session_id=$2 AND grant_data IS NOT NULL AND expires_at>clock_timestamp()
		ORDER BY expires_at DESC LIMIT 1`, user.ID, user.SessionID).Scan(&data)
	var grant admission.Grant
	if err == nil {
		err = json.Unmarshal(data, &grant)
	}
	return grant, err
}

// The room owns the countdown and the actor revision. The worker handles
// permission checks and linked-room admission outside the simulation tick.
func (s *Service) RunRevival(ctx context.Context, host string, localRooms func() []directory.RoomView,
	roomSeats func(string) []admission.ActivitySeat, logger *slog.Logger) {
	jobs.Periodic(ctx, 250*time.Millisecond, 4*time.Second, nil, func(work context.Context) {
		if err := s.continueRevivalPassages(work, host); err != nil && work.Err() == nil {
			logger.Warn("Automatic recovery passage deferred", "error", err)
		}
		for _, room := range localRooms() {
			if layout := s.layouts[room.Mode]; layout == nil || layout.Home || layout.Dungeon != nil && !layout.Dungeon.Quest {
				continue
			}
			for _, seat := range roomSeats(room.ID) {
				if work.Err() != nil {
					return
				}
				if !seat.Connected || combat.ReadView(seat.Actor).GetReviveAtTick() == 0 {
					continue
				}
				var formation combat.FormationProgress
				if json.Unmarshal(seat.Actor.SeatData, &formation) != nil || !formation.ReviveReady {
					continue
				}
				if err := s.reviveAutomatically(work, host, room, seat); err != nil && !benignRevivalError(err) && work.Err() == nil {
					logger.Warn("Automatic recovery deferred", "room", room.ID, "error", err)
				}
			}
		}
	})
}

func benignRevivalError(err error) bool {
	return postgres.IsMissing(err) || errors.Is(err, postgres.ErrNotFound) || errors.Is(err, identity.ErrForbidden) || errors.Is(err, identity.ErrUnauthorized) ||
		errors.Is(err, errRosterStillAlive) || errors.Is(err, netcode.ErrRoomClosed)
}

func (s *Service) reviveAutomatically(ctx context.Context, host string, room directory.RoomView, seat admission.ActivitySeat) error {
	user := identity.Identity{Account: identity.Account{ID: seat.Account}, SessionID: seat.Session, Scope: "game"}
	target, err := s.reviveOnAuthority(ctx, room.ID, user, seat.Character, &seat.Actor)
	if err != nil || target.mapKey == "" {
		return err
	}
	digest := sha256.Sum256(fmt.Appendf(nil, "%s/%s/%d/%d/%d", room.ID, seat.Character, seat.Actor.ID,
		seat.Actor.MotionRevision, combat.ReadView(seat.Actor).GetReviveAtTick()))
	passage := revivalPassage{key: fmt.Sprintf("auto-%x", digest), source: room.ID, character: seat.Character, user: user,
		destination: revivalPassageDestination{Mode: target.mapKey, Beacon: target.point, Accident: target.accident}}
	destination, err := json.Marshal(passage.destination)
	if err != nil {
		return err
	}
	_, err = s.Store.DB().ExecContext(ctx, `INSERT INTO player_revival_passages
		(request_key,account_id,character_id,session_id,host_id,source_room,destination,expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,clock_timestamp()+interval '2 minutes') ON CONFLICT (request_key) DO NOTHING`,
		passage.key, user.ID, seat.Character, user.SessionID, host, room.ID, destination)
	return err
}

func (s *Service) continueRevivalPassages(ctx context.Context, host string) error {
	rows, err := s.Store.DB().QueryContext(ctx, `SELECT request_key,account_id,character_id,session_id,source_room,destination
		FROM player_revival_passages WHERE host_id=$1 AND grant_data IS NULL AND expires_at>clock_timestamp()
		ORDER BY expires_at LIMIT 16`, host)
	if err != nil {
		return err
	}
	defer rows.Close()
	var pending []revivalPassage
	for rows.Next() {
		var passage revivalPassage
		var raw []byte
		if err := rows.Scan(&passage.key, &passage.user.ID, &passage.character, &passage.user.SessionID, &passage.source, &raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &passage.destination); err != nil {
			return err
		}
		passage.user.Scope = "game"
		pending = append(pending, passage)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	var all []error
	for _, passage := range pending {
		if err := s.finishRevivalPassage(ctx, passage); err != nil {
			all = append(all, err)
		}
	}
	return errors.Join(all...)
}

func (s *Service) finishRevivalPassage(ctx context.Context, passage revivalPassage) error {
	target := revivalDestination{mapKey: passage.destination.Mode, point: passage.destination.Beacon, accident: passage.destination.Accident}
	grant, err := s.reviveBetweenMaps(ctx, passage.source, passage.user, passage.character, passage.key, target)
	if benignRevivalError(err) {
		_, err = s.Store.DB().ExecContext(ctx, `DELETE FROM player_revival_passages WHERE request_key=$1 AND grant_data IS NULL`, passage.key)
		return err
	}
	if err != nil {
		return err
	}
	data, err := json.Marshal(grant)
	if err != nil {
		return err
	}
	_, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		if err := identity.LockGameSession(ctx, tx, passage.user); err != nil {
			return struct{}{}, err
		}
		updated, err := tx.ExecContext(ctx, `UPDATE player_revival_passages SET grant_data=$2,expires_at=$3
			WHERE request_key=$1 AND grant_data IS NULL`, passage.key, data, grant.ExpiresAt)
		if err != nil {
			return struct{}{}, err
		}
		count, err := updated.RowsAffected()
		if err != nil || count == 0 {
			return struct{}{}, err
		}
		return struct{}{}, inbox.NotifyTx(ctx, tx, passage.user.ID, "revival/"+passage.key, "revival_ready",
			map[string]string{"source_room": passage.source, "room": grant.Room.ID})
	})
	return err
}

func (s *Service) PruneRevivalPassages(ctx context.Context) error {
	_, err := s.Store.DB().ExecContext(ctx, `DELETE FROM player_revival_passages WHERE expires_at<=clock_timestamp()`)
	return err
}
