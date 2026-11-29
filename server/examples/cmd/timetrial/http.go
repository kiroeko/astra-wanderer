package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"time"

	app "github.com/kiroeko/astra-wanderer/server/platform/application/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	boardshttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/sessions"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type trialHTTP struct {
	db        *sql.DB
	passwords *credentials.Passwords
}

func newRoutes(db *sql.DB, passwords *credentials.Passwords) (*http.ServeMux, error) {
	s := trialHTTP{db: db, passwords: passwords}
	mux := http.NewServeMux()
	public := func(pattern string, handle httpapi.Endpoint) { mux.Handle(pattern, endpoint(handle)) }
	player := func(pattern string, handle httpapi.AccountEndpoint) {
		public(pattern, func(w http.ResponseWriter, r *http.Request) error {
			user, err := s.gameIdentity(r)
			if err != nil {
				return err
			}
			return handle(w, r, user)
		})
	}
	if err := sessions.RegisterPassword(public, player, sessions.PasswordUseCases{
		Create: s.register,
		Login: func(ctx context.Context, email, password string) (identity.Session, error) {
			return identity.LoginGamePassword(ctx, db, passwords, email, password)
		},
		Refresh: func(ctx context.Context, token string) (identity.Session, error) {
			return identity.Refresh(ctx, db, token)
		},
		Logout: func(ctx context.Context, user identity.Identity) error {
			return identity.Logout(ctx, db, user)
		},
	}, nil); err != nil {
		return nil, err
	}
	mux.Handle("POST /v1/admin/sessions", endpoint(s.loginOperator))
	boardshttp.RegisterScoreboardRoutes(mux, boardshttp.RequirePlayer(s.requirePlayer), app.NewQueries(scoreboards.New(db)))
	boardshttp.RegisterOperatorScoreboardRoutes(mux, boardshttp.RequireOperator(s.authorizeOperator), app.NewModeration(db))
	return mux, nil
}

func (s trialHTTP) register(ctx context.Context, input sessions.Registration) (identity.Account, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return identity.Account{}, err
	}
	defer tx.Rollback()
	account, err := identity.CreatePasswordAccount(ctx, tx, s.passwords, input.Email, input.DisplayName, input.Password, identity.Player)
	if err != nil {
		return identity.Account{}, err
	}
	if err := scoreboards.RegisterAccountParticipantTx(ctx, tx, account.ID); err != nil {
		return identity.Account{}, err
	}
	if err := tx.Commit(); err != nil {
		return identity.Account{}, err
	}
	return account, nil
}

type loginInput struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (s trialHTTP) loginOperator(w http.ResponseWriter, r *http.Request) error {
	var input loginInput
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	ctx := r.Context()
	session, err := identity.LoginPasswordOnlyOperator(ctx, s.db, s.passwords, input.Email, input.Password)
	return createdSession(w, session, err)
}

func (s trialHTTP) authenticate(r *http.Request) (identity.Identity, error) {
	return httpapi.AuthenticateBearer(r, func(ctx context.Context, token string) (identity.Identity, error) {
		return identity.Authenticate(ctx, s.db, token)
	})
}

func (s trialHTTP) gameIdentity(r *http.Request) (identity.Identity, error) {
	user, err := s.authenticate(r)
	if err == nil && user.Scope != "game" {
		return identity.Identity{}, identity.ErrForbidden
	}
	return user, err
}

func (s trialHTTP) requirePlayer(r *http.Request) error {
	_, err := s.gameIdentity(r)
	return err
}

func (s trialHTTP) authorizeOperator(r *http.Request, permission string) (identity.Identity, error) {
	user, err := s.authenticate(r)
	if err != nil {
		return identity.Identity{}, err
	}
	return user, staff.Authorize(r.Context(), s.db, user, permission)
}

func createdSession(w http.ResponseWriter, session identity.Session, err error) error {
	if err != nil {
		return err
	}
	httpjson.Write(w, http.StatusCreated, session)
	return nil
}

func endpoint(handle func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := handle(w, r.WithContext(ctx)); err != nil {
			status, code := requestError(err)
			if status == http.StatusInternalServerError {
				slog.ErrorContext(ctx, "Time trial request", "error", err, "route", r.Pattern)
			}
			httpjson.Write(w, status, map[string]string{"code": code})
		}
	}
}

func requestError(err error) (int, string) {
	var pg interface{ SQLState() string }
	switch {
	case errors.Is(err, httpjson.ErrInvalid), errors.Is(err, identity.ErrInvalidAccount):
		return http.StatusBadRequest, "invalid"
	case errors.Is(err, identity.ErrUnauthorized):
		return http.StatusUnauthorized, "unauthorized"
	case errors.Is(err, identity.ErrForbidden), errors.Is(err, identity.ErrOperatorPasswordChange):
		return http.StatusForbidden, "forbidden"
	case errors.Is(err, identity.ErrOperatorPasswordLocked):
		return http.StatusTooManyRequests, "busy"
	case errors.Is(err, scoreboards.ErrConflict), errors.As(err, &pg) && pg.SQLState() == "23505":
		return http.StatusConflict, "conflict"
	default:
		return http.StatusInternalServerError, "internal"
	}
}
