package backend

import (
	"net/http"
)

func (a *API) registerPartyRoutes() {
	a.protect("POST /v1/presence", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := a.store.Heartbeat(r.Context(), user); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	a.protect("GET /v1/parties/current", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		party, err := a.store.PartyFor(r.Context(), user.ID)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, struct {
			Party *Party `json:"party"`
		}{party})
		return nil
	})
	a.protect("POST /v1/parties", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var body struct {
			Capacity int `json:"capacity"`
		}
		if err := readJSON(w, r, &body); err != nil {
			return err
		}
		party, err := a.store.CreateParty(r.Context(), user.ID, body.Capacity)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, party)
		return nil
	})
	a.protect("GET /v1/party-invites", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		invites, err := a.store.PartyInvites(r.Context(), user.ID)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, invites)
		return nil
	})
	a.protect("POST /v1/parties/{party}/invites", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var body struct {
			AccountID string `json:"account_id"`
		}
		if err := readJSON(w, r, &body); err != nil {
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
	a.protect("POST /v1/parties/{party}/invites/{invite}/accept", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.routeLobby(w, r); forwarded || err != nil {
			return err
		}
		id := r.PathValue("party")
		var party *Party
		err := a.matcher.editParty(id, func() error {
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
	a.protect("DELETE /v1/party-invites/{invite}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := a.store.DeclinePartyInvite(r.Context(), user.ID, r.PathValue("invite")); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	a.protect("PATCH /v1/parties/{party}/members/me", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.routeLobby(w, r); forwarded || err != nil {
			return err
		}
		var body struct {
			CharacterID string `json:"character_id"`
			Ready       bool   `json:"ready"`
		}
		if err := readJSON(w, r, &body); err != nil {
			return err
		}
		id := r.PathValue("party")
		if err := a.matcher.editParty(id, func() error {
			return a.store.ReadyParty(r.Context(), user.ID, id, body.CharacterID, body.Ready)
		}); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	a.protect("DELETE /v1/parties/{party}/members/me", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.routeLobby(w, r); forwarded || err != nil {
			return err
		}
		id := r.PathValue("party")
		if err := a.matcher.editParty(id, func() error {
			return a.store.LeaveParty(r.Context(), user.ID, id)
		}); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	a.protect("GET /v1/matchmaking/current", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.routeLobby(w, r); forwarded || err != nil {
			return err
		}
		status, err := a.matcher.Current(r.Context(), user.ID)
		return respond(w, status, err)
	})
	a.protect("POST /v1/matchmaking", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.routeLobby(w, r); forwarded || err != nil {
			return err
		}
		var request MatchRequest
		if err := readJSON(w, r, &request); err != nil {
			return err
		}
		ticket, err := a.matcher.submit(r.Context(), user, request, a.store)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, ticket)
		return nil
	})
	a.protect("DELETE /v1/matchmaking/current", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.routeLobby(w, r); forwarded || err != nil {
			return err
		}
		if err := a.matcher.Cancel(r.Context(), user.ID); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
}
