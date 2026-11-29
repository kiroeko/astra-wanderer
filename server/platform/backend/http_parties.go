package backend

import (
	"context"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func (a *API) registerPartyRoutes() {
	const live = "GET /v1/parties/live"
	a.mux.HandleFunc(live, func(w http.ResponseWriter, r *http.Request) {
		if err := a.streamParty(w, r); err != nil {
			a.writeError(w, live, err)
		}
	})
	a.Protect("POST /v1/presence", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := a.store.Heartbeat(r.Context(), user); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	a.Protect("GET /v1/parties/current", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		party, err := a.store.PartyFor(r.Context(), user.ID)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, struct {
			Party *Party `json:"party"`
		}{party})
		return nil
	})
	a.Protect("GET /v1/parties", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		query, err := readPartyDirectoryQuery(r.URL.Query())
		if err != nil {
			return err
		}
		parties, err := runGameREST(a, r, user, "parties.directory", query,
			func(ctx context.Context, projected PartyDirectoryQuery) (PartyDirectoryPage, error) {
				return a.store.ListParties(ctx, user.ID, projected)
			})
		return Respond(w, parties, err)
	})
	a.Protect("POST /v1/parties", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var body struct {
			Capacity int `json:"capacity"`
			PartySettings
		}
		if err := ReadJSON(w, r, &body); err != nil {
			return err
		}
		party, err := a.store.CreatePartyWithSettings(r.Context(), user.ID, body.Capacity, body.PartySettings)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, party)
		return nil
	})
	a.Protect("PATCH /v1/parties/{party}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var body PartySettingsUpdate
		if err := ReadJSON(w, r, &body); err != nil {
			return err
		}
		return emptyResponse(w, a.store.UpdatePartySettings(r.Context(), r.PathValue("party"), user.ID, body))
	})
	a.Protect("POST /v1/parties/{party}/join", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		result, err := a.matcher.JoinParty(r.Context(), r.PathValue("party"), user.ID)
		return Respond(w, result, err)
	})
	a.Protect("POST /v1/parties/{party}/data", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var data PartyDataSend
		if err := ReadJSON(w, r, &data); err != nil {
			return err
		}
		return emptyResponse(w, a.store.SendPartyData(r.Context(), user, r.PathValue("party"), data))
	})
	a.Protect("GET /v1/parties/{party}/join-requests", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		requests, err := a.store.PartyJoinRequests(r.Context(), r.PathValue("party"), user.ID)
		return Respond(w, requests, err)
	})
	a.Protect("POST /v1/parties/{party}/join-requests/{request}/accept", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		return emptyResponse(w, a.matcher.AcceptPartyJoin(r.Context(), r.PathValue("party"), user.ID, r.PathValue("request")))
	})
	a.Protect("DELETE /v1/parties/{party}/join-requests/{request}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		return emptyResponse(w, a.store.RemovePartyJoinRequest(r.Context(), r.PathValue("party"), user.ID, r.PathValue("request")))
	})
	a.Protect("GET /v1/party-invites", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		invites, err := a.store.PartyInvites(r.Context(), user.ID)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, invites)
		return nil
	})
	a.Protect("POST /v1/parties/{party}/invites", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var body struct {
			AccountID string `json:"account_id"`
		}
		if err := ReadJSON(w, r, &body); err != nil {
			return err
		}
		invite, err := a.store.InviteParty(r.Context(), r.PathValue("party"), user.ID, body.AccountID)
		if err != nil {
			return err
		}
		invite.FromName = user.DisplayName
		writeJSON(w, http.StatusCreated, invite)
		return nil
	})
	a.Protect("POST /v1/parties/{party}/invites/{invite}/accept", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		id := r.PathValue("party")
		var party *Party
		err := a.matcher.withEditableParty(r.Context(), id, func() error {
			var err error
			party, err = a.store.AcceptPartyInvite(r.Context(), user.ID, id, r.PathValue("invite"))
			return err
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, party)
		return nil
	})
	a.Protect("DELETE /v1/party-invites/{invite}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := a.store.DeclinePartyInvite(r.Context(), user.ID, r.PathValue("invite")); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	a.Protect("PATCH /v1/parties/{party}/members/me", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var body struct {
			CharacterID string `json:"character_id"`
			Ready       bool   `json:"ready"`
		}
		if err := ReadJSON(w, r, &body); err != nil {
			return err
		}
		id := r.PathValue("party")
		if err := a.matcher.withEditableParty(r.Context(), id, func() error {
			return a.store.ReadyParty(r.Context(), user.ID, id, body.CharacterID, body.Ready)
		}); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	a.Protect("DELETE /v1/parties/{party}/members/me", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		id := r.PathValue("party")
		if err := a.matcher.withEditableParty(r.Context(), id, func() error {
			return a.store.LeaveParty(r.Context(), user.ID, id)
		}); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	a.Protect("PATCH /v1/parties/{party}/leader", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var body struct {
			AccountID string `json:"account_id"`
		}
		if err := ReadJSON(w, r, &body); err != nil {
			return err
		}
		return emptyResponse(w, a.matcher.TransferPartyLeadership(r.Context(), r.PathValue("party"), user.ID, body.AccountID))
	})
	a.Protect("DELETE /v1/parties/{party}/members/{account}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		return emptyResponse(w, a.matcher.RemovePartyMember(r.Context(), r.PathValue("party"), user.ID, r.PathValue("account")))
	})
	a.Protect("DELETE /v1/parties/{party}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		return emptyResponse(w, a.matcher.CloseParty(r.Context(), r.PathValue("party"), user.ID))
	})
	a.Protect("GET /v1/matchmaking/current", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		status, err := a.matcher.Current(r.Context(), user.ID)
		status, err = matchGrantForSession(status, err, user.SessionID)
		return Respond(w, status, err)
	})
	a.Protect("POST /v1/matchmaking", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var request matchmaking.Request
		if err := ReadJSON(w, r, &request); err != nil {
			return err
		}
		ticket, err := a.matcher.submit(r.Context(), user, request)
		ticket, err = matchGrantForSession(ticket, err, user.SessionID)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, ticket)
		return nil
	})
	a.Protect("DELETE /v1/matchmaking/current", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := a.matcher.Cancel(r.Context(), user.ID); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	a.Protect("DELETE /v1/matchmaking/tickets/{ticket}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		return emptyResponse(w, a.matcher.CancelTicket(r.Context(), user.ID, r.PathValue("ticket")))
	})
	a.Protect("POST /v1/matchmaking/tickets/{ticket}/confirmations/{confirmation}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var body struct {
			Accept *bool `json:"accept"`
		}
		if err := ReadJSON(w, r, &body); err != nil || body.Accept == nil {
			return ErrInvalid
		}
		result, err := a.matcher.DecideConfirmation(r.Context(), user.ID, r.PathValue("ticket"), r.PathValue("confirmation"), *body.Accept)
		result, err = matchGrantForSession(result, err, user.SessionID)
		return Respond(w, result, err)
	})
}

func matchGrantForSession(status matchmaking.Status, err error, session string) (matchmaking.Status, error) {
	if err == nil && status.Grant != nil && !roomGrantAllowsSession(status.GrantSession, session) {
		return matchmaking.Status{}, ErrForbidden
	}
	return status, err
}
