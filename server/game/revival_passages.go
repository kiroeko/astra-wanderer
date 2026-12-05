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
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

var errRevivalPending = &httpapi.HTTPError{Status: http.StatusServiceUnavailable, Code: "revival_reentry_pending",
	Message: "the revival ticket is being prepared for this device"}

func (s *Service) currentRevival(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	grant, err := s.readRevivalGrant(r.Context(), user)
	if postgres.IsMissing(err) {
		err = postgres.ErrNotFound
	} else if errors.Is(err, scene.ErrRevivalPending) {
		err = errRevivalPending
	}
	w.Header().Set("Cache-Control", "no-store")
	return httpjson.OK(w, grant, err)
}

func (s *Service) readRevivalGrant(ctx context.Context, user identity.Identity) (admission.Grant, error) {
	grant, err := scene.ReadRevivalGrant(ctx, s.Store.DB(), user)
	if s.ActivityRooms == nil || err != nil && !errors.Is(err, scene.ErrRevivalPending) {
		return grant, err
	}
	held, lookupErr := s.ActivityRooms.CharacterRoom(ctx, grant.Character)
	if postgres.IsMissing(lookupErr) || errors.Is(lookupErr, postgres.ErrNotFound) || lookupErr == nil && held.ID != grant.Room.ID {
		// A retired target leaves the game free to resolve its normal safe landing.
		return admission.Grant{}, sql.ErrNoRows
	}
	if lookupErr != nil {
		return admission.Grant{}, lookupErr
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
	if errors.Is(err, identity.ErrForbidden) && s.ActivityRooms != nil {
		// A new device can hold the source seat without having rejoined yet.
		// Keep the work until that seat can supply a live actor again.
		held, lookupErr := s.ActivityRooms.CharacterRoom(ctx, passage.Character)
		if lookupErr == nil && (held.ID == passage.Source || held.ID == passage.Target) {
			return nil
		}
		if lookupErr != nil && !postgres.IsMissing(lookupErr) && !errors.Is(lookupErr, postgres.ErrNotFound) {
			return lookupErr
		}
	}
	if benignRevivalError(err) {
		return scene.DiscardRevival(ctx, s.Store.DB(), passage)
	}
	if err != nil {
		return err
	}
	return scene.PublishRevival(ctx, s.Store.DB(), passage, grant)
}

func (s *Service) PruneRevivalPassages(ctx context.Context) error {
	return scene.PruneRevivalPassages(ctx, s.Store.DB())
}
