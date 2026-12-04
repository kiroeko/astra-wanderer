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

type PasswordUseCases struct {
	Create      func(context.Context, identity.PasswordRegistration) (identity.Account, error)
	Login       func(context.Context, string, string) (identity.Session, error)
	DeviceLogin func(context.Context, PasswordLogin) (PasswordLoginResult, error)
	Refresh     func(context.Context, string) (identity.Session, error)
	Logout      func(context.Context, identity.Identity) error
}

type PasswordLogin struct {
	Username       string `json:"username"`
	Password       string `json:"password"`
	ReplaceSession string `json:"replace_session,omitempty"`
}

type PasswordLoginResult struct {
	*identity.Session
	ConfirmSession string       `json:"confirm_session,omitempty"`
	Handoff        *RoomHandoff `json:"handoff,omitempty"`
}

type RoomHandoff struct {
	Room        string `json:"room_id"`
	Character   string `json:"character_id"`
	ResumeToken string `json:"resume_token"`
}

// RegisterPassword mounts the base password session routes. The public
// registrar may apply rate limiting. A host that gates login by its client
// release may supply checkLogin, which runs before reading credentials.
func RegisterPassword(public httpapi.Public, player httpapi.Player, use PasswordUseCases, checkLogin func(*http.Request) error) error {
	if public == nil || player == nil || use.Login == nil && use.DeviceLogin == nil || use.Refresh == nil || use.Logout == nil {
		return errors.New("password sessions require public and player policies, login, refresh and logout")
	}
	if use.Create != nil {
		public("POST /v1/accounts", func(w http.ResponseWriter, r *http.Request) error {
			var input identity.PasswordRegistration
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
	}
	public("POST /v1/sessions", func(w http.ResponseWriter, r *http.Request) error {
		if checkLogin != nil {
			if err := checkLogin(r); err != nil {
				return err
			}
		}
		var input PasswordLogin
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		if use.DeviceLogin != nil {
			login, err := use.DeviceLogin(r.Context(), input)
			if err != nil {
				return err
			}
			w.Header().Set("Cache-Control", "no-store")
			status := http.StatusCreated
			if login.ConfirmSession != "" {
				status = http.StatusAccepted
			}
			httpjson.Write(w, status, login)
			return nil
		}
		if input.ReplaceSession != "" {
			return httpjson.ErrInvalid
		}
		session, err := use.Login(r.Context(), input.Username, input.Password)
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
