package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	app "github.com/kiroeko/astra-wanderer/server/platform/application/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	boardshttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type trialHTTP struct {
	db        *sql.DB
	passwords *credentials.Passwords
}

func newRoutes(db *sql.DB, passwords *credentials.Passwords) *http.ServeMux {
	s := trialHTTP{db: db, passwords: passwords}
	mux := http.NewServeMux()
	mux.Handle("POST /v1/accounts", endpoint(s.register))
	mux.Handle("POST /v1/sessions", endpoint(s.login))
	mux.Handle("POST /v1/admin/sessions", endpoint(s.loginOperator))
	mux.Handle("POST /v1/sessions/refresh", endpoint(s.refresh))
	mux.Handle("DELETE /v1/sessions/current", endpoint(s.logout))
	boardshttp.RegisterScoreboardRoutes(mux, boardshttp.RequirePlayer(s.requirePlayer), app.NewQueries(scoreboards.New(db)))
	boardshttp.RegisterOperatorScoreboardRoutes(mux, boardshttp.RequireOperator(s.authorizeOperator), app.NewModeration(db))
	return mux
}

func (s trialHTTP) register(w http.ResponseWriter, r *http.Request) error {
	var input passwordAccount
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	account, err := identity.CreatePasswordAccount(ctx, tx, s.passwords, input.Email, input.DisplayName, input.Password, identity.Player)
	if err != nil {
		return err
	}
	if err := scoreboards.RegisterAccountParticipantTx(ctx, tx, account.ID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	httpjson.Write(w, http.StatusCreated, account)
	return nil
}

type loginInput struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (s trialHTTP) login(w http.ResponseWriter, r *http.Request) error {
	var input loginInput
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	session, err := identity.LoginGamePassword(r.Context(), s.db, s.passwords, input.Email, input.Password)
	return createdSession(w, session, err)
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

func (s trialHTTP) refresh(w http.ResponseWriter, r *http.Request) error {
	var input struct {
		Token string `json:"refresh_token"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	session, err := identity.Refresh(r.Context(), s.db, input.Token)
	return createdSession(w, session, err)
}

func (s trialHTTP) logout(w http.ResponseWriter, r *http.Request) error {
	user, err := s.authenticate(r)
	if err != nil {
		return err
	}
	if err := identity.Logout(r.Context(), s.db, user); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s trialHTTP) authenticate(r *http.Request) (identity.Identity, error) {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return identity.Identity{}, identity.ErrUnauthorized
	}
	return identity.Authenticate(r.Context(), s.db, token)
}

func (s trialHTTP) requirePlayer(r *http.Request) error {
	user, err := s.authenticate(r)
	if err == nil && user.Scope != "game" {
		return identity.ErrForbidden
	}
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
