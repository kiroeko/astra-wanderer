package formations

import (
	"context"
	"database/sql"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

var ErrLocked = &httpapi.HTTPError{Status: http.StatusConflict, Code: "formation_locked",
	Message: "the formation cannot be changed during this activity"}
var ErrEmpty = &httpapi.HTTPError{Status: http.StatusConflict, Code: "formation_empty",
	Message: "the active formation needs at least one character"}

type Service struct {
	db       *sql.DB
	hasSeat  func(context.Context, *sql.Tx, string) (bool, error)
	activate func(context.Context, *sql.Tx, string, Preset) error
}

func New(db *sql.DB, hasSeat func(context.Context, *sql.Tx, string) (bool, error),
	activate func(context.Context, *sql.Tx, string, Preset) error) Service {
	return Service{db: db, hasSeat: hasSeat, activate: activate}
}

func (s Service) RegisterRoutes(protect httpapi.Player) {
	const base = "/v1/player-save/formations"
	protect("GET "+base, func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		result, err := List(r.Context(), s.db, user.ID)
		return httpjson.OK(w, result, err)
	})
	protect("POST "+base, s.saveFormation)
	protect("PUT "+base+"/{formation}", s.saveFormation)
	protect("PUT "+base+"/{formation}/active", s.selectSavedFormation)
}

func LockSessionTx(ctx context.Context, tx *sql.Tx, user identity.Identity) error {
	if err := identity.LockAccounts(ctx, tx, user.ID); err != nil {
		return err
	}
	if err := identity.LockGameSession(ctx, tx, user); err != nil {
		return err
	}
	return LockSaveTx(ctx, tx, user.ID)
}

func (s Service) saveFormation(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input struct {
		Name       string   `json:"name"`
		Characters []string `json:"character_ids"`
	}
	if err := httpjson.Read(w, r, &input); err != nil || input.Characters == nil {
		return postgres.ErrInvalid
	}
	draft := Preset{ID: r.PathValue("formation"), Name: input.Name, Characters: input.Characters}
	result, err := s.Save(r.Context(), user, draft)
	return httpjson.OK(w, result, err)
}

func (s Service) Save(ctx context.Context, user identity.Identity, draft Preset) (Preset, error) {
	if draft.Active || draft.Characters == nil || draft.ID != "" && !keys.Valid(draft.ID, 64) || Validate(draft) != nil {
		return Preset{}, postgres.ErrInvalid
	}
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (Preset, error) {
		if err := LockSessionTx(ctx, tx, user); err != nil {
			return Preset{}, err
		}
		if draft.ID != "" {
			current, err := Read(ctx, tx, user.ID, draft.ID)
			if err != nil {
				return Preset{}, err
			}
			if current.Active && len(draft.Characters) == 0 {
				return Preset{}, ErrEmpty
			}
			if !slices.Equal(current.Characters, draft.Characters) {
				if current.Active && s.hasSeat != nil {
					held, err := s.hasSeat(ctx, tx, user.ID)
					if err != nil {
						return Preset{}, err
					}
					if held {
						return Preset{}, ErrLocked
					}
				}
				saved, err := SaveTx(ctx, tx, user.ID, draft)
				if err != nil {
					return Preset{}, err
				}
				if saved.Active {
					return saved, s.activate(ctx, tx, user.ID, saved)
				}
				return saved, nil
			}
		}
		return SaveTx(ctx, tx, user.ID, draft)
	})
}

func (s Service) selectSavedFormation(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	id, ctx := r.PathValue("formation"), r.Context()
	if !keys.Valid(id, 64) {
		return postgres.ErrInvalid
	}
	result, err := postgres.InTx(ctx, s.db, func(tx *sql.Tx) (Preset, error) {
		if err := LockSessionTx(ctx, tx, user); err != nil {
			return Preset{}, err
		}
		if s.hasSeat != nil {
			active, err := s.hasSeat(ctx, tx, user.ID)
			if err != nil {
				return Preset{}, err
			}
			if active {
				return Preset{}, ErrLocked
			}
		}
		formation, err := Read(ctx, tx, user.ID, id)
		if postgres.IsMissing(err) {
			return Preset{}, postgres.ErrNotFound
		}
		if err != nil {
			return Preset{}, err
		}
		formation.Active = true
		return formation, s.activate(ctx, tx, user.ID, formation)
	})
	return httpjson.OK(w, result, err)
}
