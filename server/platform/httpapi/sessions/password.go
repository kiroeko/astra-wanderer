// Package sessions mounts account and session HTTP endpoints.
package sessions

import (
	"context"
	"errors"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type Registration struct {
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
}

type PasswordUseCases struct {
	Create  func(context.Context, Registration) (identity.Account, error)
	Login   func(context.Context, string, string) (identity.Session, error)
	Refresh func(context.Context, string) (identity.Session, error)
	Logout  func(context.Context, identity.Identity) error
}

// RegisterPassword mounts the base password session routes. The public
// registrar may apply rate limiting. A host that gates login by its client
// release may supply checkLogin, which runs before reading credentials.
func RegisterPassword(public httpapi.Public, player httpapi.Player, use PasswordUseCases, checkLogin func(*http.Request) error) error {
	if public == nil || player == nil || use.Create == nil || use.Login == nil || use.Refresh == nil || use.Logout == nil {
		return errors.New("password sessions require public and player policies and all session use cases")
	}
	public("POST /v1/accounts", func(w http.ResponseWriter, r *http.Request) error {
		var input Registration
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		account, err := use.Create(r.Context(), input)
		if err != nil {
			return err
		}
		httpjson.Write(w, http.StatusCreated, account)
		return nil
	})
	public("POST /v1/sessions", func(w http.ResponseWriter, r *http.Request) error {
		if checkLogin != nil {
			if err := checkLogin(r); err != nil {
				return err
			}
		}
		var input struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		session, err := use.Login(r.Context(), input.Email, input.Password)
		if err != nil {
			return err
		}
		httpjson.Write(w, http.StatusCreated, session)
		return nil
	})
	public("POST /v1/sessions/refresh", func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Token string `json:"refresh_token"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		session, err := use.Refresh(r.Context(), input.Token)
		return httpjson.OK(w, session, err)
	})
	player("DELETE /v1/sessions/current", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		if err := use.Logout(r.Context(), user); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	return nil
}
