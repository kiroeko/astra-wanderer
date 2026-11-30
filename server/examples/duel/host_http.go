//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package duel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	matchhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/matchmaking"
	roomhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/rooms"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/sessions"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func routes(store *backend.Store, rooms *backend.Rooms, matches *backend.Matchmaker, logger *slog.Logger) (http.Handler, error) {
	mux := http.NewServeMux()
	public := func(pattern string, handle httpapi.Endpoint) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := handle(w, r); err != nil {
				writeError(w, r, err, logger)
			}
		})
	}
	player := func(pattern string, handle httpapi.AccountEndpoint) {
		public(pattern, func(w http.ResponseWriter, r *http.Request) error {
			user, err := httpapi.AuthenticateBearer(r, store.Authenticate)
			if err != nil {
				return err
			}
			if user.Scope != "game" {
				return identity.ErrForbidden
			}
			return handle(w, r, user)
		})
	}
	if err := sessions.RegisterPassword(public, player, sessions.PasswordUseCases{
		Create: func(ctx context.Context, input sessions.Registration) (identity.Account, error) {
			return store.CreateAccount(ctx, input.Email, input.DisplayName, input.Password, identity.Player)
		}, Login: store.Login, Refresh: store.Refresh, Logout: store.Logout,
	}, nil); err != nil {
		return nil, err
	}
	player("POST /v1/characters", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input struct {
			Name string `json:"name"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		profile, err := postgres.InTx(r.Context(), store.DB(), func(tx *sql.Tx) (characters.Profile, error) {
			return characters.Create(r.Context(), tx, user.ID, input.Name, "duelist", json.RawMessage(`{}`))
		})
		if err == nil {
			httpjson.Write(w, http.StatusCreated, profile)
		}
		return err
	})
	if err := roomhttp.RegisterModes(player, rooms.Modes); err != nil {
		return nil, err
	}
	if err := rooms.RegisterPlayerAdmission(player, nil); err != nil {
		return nil, err
	}
	if err := matchhttp.RegisterTickets(player, matches); err != nil {
		return nil, err
	}
	return mux, nil
}

func writeError(w http.ResponseWriter, r *http.Request, err error, logger *slog.Logger) {
	var status int
	switch {
	case errors.Is(err, httpjson.ErrInvalid), errors.Is(err, postgres.ErrInvalid), errors.Is(err, netcode.ErrInvalidAdmission):
		status = http.StatusBadRequest
	case errors.Is(err, identity.ErrUnauthorized):
		status = http.StatusUnauthorized
	case errors.Is(err, identity.ErrForbidden):
		status = http.StatusForbidden
	case errors.Is(err, postgres.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, postgres.ErrConflict), errors.Is(err, netcode.ErrRoomFull), errors.Is(err, netcode.ErrRoomLocked), errors.Is(err, admission.ErrPaused):
		status = http.StatusConflict
	case errors.Is(err, postgres.ErrLimit), errors.Is(err, netcode.ErrRoomBusy):
		status = http.StatusTooManyRequests
	case errors.Is(err, directory.ErrUnavailable):
		status = http.StatusServiceUnavailable
	default:
		status = http.StatusInternalServerError
		logger.ErrorContext(r.Context(), "Duel request failed", "path", r.URL.Path, "error", err)
	}
	httpjson.Write(w, status, map[string]string{"message": http.StatusText(status)})
}
