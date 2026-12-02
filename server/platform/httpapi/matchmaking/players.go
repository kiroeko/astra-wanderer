// Package matchmaking mounts ticket and queue operations without a room host.
package matchmaking

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

// Tickets owns the queue and placement rules. The HTTP adapter guards any
// login-bound grant before it leaves the service.
type Tickets interface {
	Current(ctx context.Context, account string) (matchmaking.Status, error)
	Submit(context.Context, identity.Identity, matchmaking.Request) (matchmaking.Status, error)
	Cancel(ctx context.Context, account string) error
	CancelTicket(ctx context.Context, account, ticket string) error
	DecideConfirmation(ctx context.Context, account, ticket, confirmation string, accept bool, selection json.RawMessage) (matchmaking.Status, error)
}

func RegisterTickets(player httpapi.Player, tickets Tickets) error {
	if player == nil || tickets == nil {
		return errors.New("matchmaking requires player authentication and a ticket service")
	}
	player("GET /v1/matchmaking/current", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		status, err := tickets.Current(r.Context(), user.ID)
		status, err = matchGrantForSession(status, err, user.SessionID)
		return httpjson.OK(w, status, err)
	})
	player("POST /v1/matchmaking", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var request matchmaking.Request
		if err := httpjson.Read(w, r, &request); err != nil {
			return err
		}
		ticket, err := tickets.Submit(r.Context(), user, request)
		ticket, err = matchGrantForSession(ticket, err, user.SessionID)
		if err != nil {
			return err
		}
		httpjson.Write(w, http.StatusCreated, ticket)
		return nil
	})
	player("DELETE /v1/matchmaking/current", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		if err := tickets.Cancel(r.Context(), user.ID); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	player("DELETE /v1/matchmaking/tickets/{ticket}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		return httpjson.NoContent(w, tickets.CancelTicket(r.Context(), user.ID, r.PathValue("ticket")))
	})
	player("POST /v1/matchmaking/tickets/{ticket}/confirmations/{confirmation}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var body struct {
			Accept    *bool            `json:"accept"`
			Selection *json.RawMessage `json:"selection"`
		}
		if err := httpjson.Read(w, r, &body); err != nil || body.Accept == nil {
			return httpjson.ErrInvalid
		}
		var selection json.RawMessage
		if body.Selection != nil {
			selection = *body.Selection
		}
		result, err := tickets.DecideConfirmation(r.Context(), user.ID, r.PathValue("ticket"), r.PathValue("confirmation"), *body.Accept, selection)
		result, err = matchGrantForSession(result, err, user.SessionID)
		return httpjson.OK(w, result, err)
	})
	return nil
}

func matchGrantForSession(status matchmaking.Status, err error, session string) (matchmaking.Status, error) {
	if err == nil && status.Grant != nil && !admission.AllowsSession(status.GrantSession, session) {
		return matchmaking.Status{}, identity.ErrForbidden
	}
	return status, err
}
