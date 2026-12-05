package game

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/scene"

	"github.com/kiroeko/astra-wanderer/server/game/home"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

const gameplayReplyWindow = 20 * time.Second

func (s *Service) registerWorldVisits(routes PlayerRoutes) {
	const base = "/v1/player-save/world-visits"
	routes.Protect("GET "+base, func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		requests, err := admission.VisitRequests(r.Context(), s.Store.DB(), user.ID)
		return httpjson.OK(w, requests, err)
	})
	routes.Protect("POST "+base+"/{owner}", s.requestPlayerWorld)
	routes.Protect("POST "+base+"/{owner}/enter", s.enterPlayerWorld)
	routes.Protect("GET "+base+"/current", s.currentWorldVisit)
	routes.Protect("POST "+base+"/current/return", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		return s.movePlayerWorld(w, r, user, "", true)
	})
	routes.Protect("POST "+base+"/{owner}/maps/{map}", s.requestPlayerWorld)
	routes.Protect("POST "+base+"/{owner}/maps/{map}/enter", s.enterPlayerWorld)
}

func (s *Service) requestPlayerWorld(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	owner, mapKey, ctx := r.PathValue("owner"), r.PathValue("map"), r.Context()
	if !keys.Valid(owner, 64) || owner == user.ID || r.URL.RawQuery != "" {
		return postgres.ErrInvalid
	}
	_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		world, character, err := s.visitDestination(ctx, tx, owner, user.ID, mapKey)
		if err != nil {
			return struct{}{}, err
		}
		if s.DepartEnteredWorld != nil {
			if _, err := s.visitSource(ctx, tx, user, character); err != nil {
				return struct{}{}, err
			}
		}
		if mapKey == "" {
			return struct{}{}, admission.RequestTimedVisitTx(ctx, tx, world, user.ID, user.SessionID, gameplayReplyWindow)
		}
		return struct{}{}, admission.RequestVisitTx(ctx, tx, world, user.ID, mapKey)
	})
	if postgres.IsMissing(err) {
		err = postgres.ErrNotFound
	}
	return httpjson.NoContent(w, err)
}

func (s *Service) enterPlayerWorld(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	owner, mapKey, ctx := r.PathValue("owner"), r.PathValue("map"), r.Context()
	if !keys.Valid(owner, 64) || mapKey != "" && !keys.Valid(mapKey, 64) || mapKey == "" && owner == user.ID || r.URL.RawQuery != "" {
		return postgres.ErrInvalid
	}
	if s.VisitSavedWorldAt == nil {
		return postgres.ErrNotFound
	}
	var world string
	var err error
	if owner == user.ID && s.enabledHomes[mapKey] {
		world, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (string, error) {
			if err := identity.LockGameSession(ctx, tx, user); err != nil {
				return "", err
			}
			save, err := readPlayerSave(ctx, tx, user.ID)
			if err != nil {
				return "", err
			}
			if _, err := s.visitSource(ctx, tx, user, save.ProtagonistID); err != nil {
				return "", err
			}
			home, err := home.OpenWorldTx(ctx, tx, user.ID, mapKey)
			return home.ID, err
		})
	} else {
		world, _, err = s.visitDestination(ctx, s.Store.DB(), owner, user.ID, mapKey)
	}
	if postgres.IsMissing(err) {
		return postgres.ErrNotFound
	}
	if err != nil {
		return err
	}
	return s.movePlayerWorld(w, r, user, world, false)
}

func (s *Service) movePlayerWorld(w http.ResponseWriter, r *http.Request, user identity.Identity, world string, returning bool) error {
	if s.DepartEnteredWorld == nil || s.VisitSavedWorldAt == nil {
		return postgres.ErrNotFound
	}
	ctx := r.Context()
	move, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (scene.VisitMove, error) {
		return s.stageWorldVisitTx(ctx, tx, user, world, returning)
	})
	if err != nil {
		return err
	}
	if move.Grant != nil {
		return httpjson.OK(w, move.Grant, nil)
	}
	grant, err := s.runVisitMove(ctx, move.ID, user.SessionID)
	if err != nil && !errors.Is(err, identity.ErrUnauthorized) && !errors.Is(err, identity.ErrForbidden) &&
		!errors.Is(err, admission.ErrForbidden) && !errors.Is(err, admission.ErrVisitsClosed) && !errors.Is(err, admission.ErrWorldOwnerOffline) {
		err = errVisitMoving
	}
	return httpjson.OK(w, grant, err)
}

func (s *Service) visitDestination(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, owner, account, mapKey string) (string, string, error) {
	var world, character string
	if mapKey == "" {
		for _, participant := range []string{owner, account} {
			unlocked, err := s.checkMultiplayerUnlock(ctx, q, participant)
			if err != nil {
				return "", "", err
			}
			if !unlocked {
				return "", "", admission.ErrVisitsClosed
			}
		}
		err := q.QueryRowContext(ctx, `SELECT host.world_id,guest.protagonist_id
			FROM player_saves host JOIN player_saves guest ON guest.account_id=$2 WHERE host.account_id=$1`,
			owner, account).Scan(&world, &character)
		return world, character, err
	}
	if !s.enabledHomes[mapKey] {
		return "", "", postgres.ErrNotFound
	}
	err := q.QueryRowContext(ctx, `SELECT p.world_id,guest.protagonist_id FROM player_home_worlds p
		JOIN world_states w ON w.id=p.world_id JOIN player_saves guest ON guest.account_id=$2
		WHERE w.owner_id=$1 AND w.mode_key=$3 AND w.retired_at IS NULL`, owner, account, mapKey).Scan(&world, &character)
	return world, character, err
}
