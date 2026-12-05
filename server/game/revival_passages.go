package game

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (s *Service) currentRevival(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	grant, err := scene.ReadRevivalGrant(r.Context(), s.Store.DB(), user)
	if postgres.IsMissing(err) {
		err = postgres.ErrNotFound
	}
	return httpjson.OK(w, grant, err)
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
	passage := scene.RevivalPassage{Key: fmt.Sprintf("auto-%x", digest), Source: room.ID, Character: seat.Character, User: user,
		Destination: scene.RevivalDestination{Mode: target.mapKey, Beacon: target.point, Accident: target.accident}}
	return scene.QueueRevival(ctx, s.Store.DB(), host, passage)
}

func (s *Service) continueRevivalPassages(ctx context.Context, host string) error {
	pending, err := scene.PendingRevivals(ctx, s.Store.DB(), host)
	if err != nil {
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

func (s *Service) finishRevivalPassage(ctx context.Context, passage scene.RevivalPassage) error {
	target := revivalDestination{mapKey: passage.Destination.Mode, point: passage.Destination.Beacon, accident: passage.Destination.Accident}
	grant, err := s.reviveBetweenMaps(ctx, passage.Source, passage.User, passage.Character, passage.Key, target)
	if benignRevivalError(err) {
		return scene.DiscardRevival(ctx, s.Store.DB(), passage.Key)
	}
	if err != nil {
		return err
	}
	return scene.PublishRevival(ctx, s.Store.DB(), passage, grant)
}

func (s *Service) PruneRevivalPassages(ctx context.Context) error {
	return scene.PruneRevivalPassages(ctx, s.Store.DB())
}
