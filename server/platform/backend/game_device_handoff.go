package backend

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/sessions"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/gameaccess"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type deviceConfirmationRequired struct{ session string }

func (deviceConfirmationRequired) Error() string { return "the current game device must be confirmed" }

func (a *API) loginGameDevice(ctx context.Context, input sessions.PasswordLogin) (sessions.PasswordLoginResult, error) {
	if input.ReplaceSession != "" && !ValidKey(input.ReplaceSession, 64) {
		return sessions.PasswordLoginResult{}, ErrInvalid
	}
	var handoff *sessions.RoomHandoff
	var retired bool
	session, err := runSessionREST(a, ctx, "sessions.login", OperationCaller{}, EmptyOperationInput{},
		func(ctx context.Context, _ EmptyOperationInput) (Session, error) {
			return identity.WithVerifiedGamePassword(ctx, a.store.db, a.store.passwords, input.Username, input.Password,
				func(tx *sql.Tx, user Identity) (Session, error) {
					held, err := a.rooms.heldDeviceSeatTx(ctx, tx, user.ID)
					if err != nil {
						return Session{}, err
					}
					previous, err := gameaccess.CurrentDevice(ctx, tx, user.ID, held.Session)
					if err != nil {
						return Session{}, err
					}
					if previous != "" && input.ReplaceSession != previous {
						return Session{}, deviceConfirmationRequired{session: previous}
					}
					issued, err := identity.IssueSession(ctx, tx, user, "")
					if err != nil {
						return Session{}, err
					}
					secret, hash := credentials.NewToken()
					generation, replaced, err := gameaccess.ReplaceDevicesTx(ctx, tx, user.ID, issued.SessionID, previous, hash)
					if err != nil {
						return Session{}, err
					}
					retired = replaced
					if previous != "" {
						if err := directory.RebindDeviceSeatsTx(ctx, tx, user.ID, previous, issued.SessionID, generation, hash); err != nil {
							return Session{}, err
						}
						if err := admission.RebindPassagesTx(ctx, tx, user.ID, previous, issued.SessionID, generation); err != nil {
							return Session{}, err
						}
						if a.rebindGameDeviceTx != nil {
							if err := a.rebindGameDeviceTx(ctx, tx, user.ID, previous, issued.SessionID); err != nil {
								return Session{}, err
							}
						}
						if held.Session == previous {
							handoff = &sessions.RoomHandoff{Room: held.Room, Character: held.Character, ResumeToken: secret}
						}
					}
					return issued, heartbeat(ctx, tx, issued.Identity)
				})
		})
	var confirmation deviceConfirmationRequired
	if errors.As(err, &confirmation) {
		return sessions.PasswordLoginResult{ConfirmSession: confirmation.session}, nil
	}
	if err != nil {
		return sessions.PasswordLoginResult{}, err
	}
	if retired {
		a.expediteRoomAccessCleanup(ctx, session.ID)
	}
	return sessions.PasswordLoginResult{Session: &session, Handoff: handoff}, nil
}

func (r *Rooms) heldDeviceSeatTx(ctx context.Context, tx *sql.Tx, account string) (directory.DeviceSeat, error) {
	if r.directory != nil {
		return directory.HeldDeviceSeatTx(ctx, tx, account)
	}
	for character, placed := range r.placementSnapshot() {
		if placed.account != account || placed.access.Session == "" || placed.room == nil {
			continue
		}
		for _, member := range placed.room.Members() {
			if member.Principal == character {
				session := placed.access.Session
				next, err := gameaccess.ReplacementDevice(ctx, tx, account, session)
				if err != nil {
					return directory.DeviceSeat{}, err
				}
				if next.Session != "" {
					session = next.Session
				}
				return directory.DeviceSeat{Room: placed.room.Name(), Character: character, Session: session}, nil
			}
		}
	}
	return directory.DeviceSeat{}, nil
}

// applyDeviceReplacement runs under the character's transition lock. The
// old link and resume hash are fenced before the new placement is published.
func (r *Rooms) applyDeviceReplacement(ctx context.Context, character string, placed placement) (bool, error) {
	if placed.room == nil {
		return false, nil
	}
	next, err := gameaccess.ReplacementDevice(ctx, r.store.db, placed.account, placed.access.Session)
	if err != nil || next.Session == "" {
		return false, err
	}
	passage := placed.passage
	authorityRoom := placed.room.Name()
	finishDeparture := passage != nil && !passage.committed && (placed.room == passage.target || passage.departure != nil)
	if finishDeparture {
		authorityRoom = passage.intent.Source
	}
	if d := r.directory; d != nil {
		bound, err := d.projection().DeviceSeatBound(ctx, d.node.ID, d.incarnation, authorityRoom, character, next.Session,
			next.Generation, next.ResumeHash)
		if err == nil && !bound && finishDeparture && authorityRoom != passage.intent.Target {
			// A lost commit reply can leave the cached receipt pending even
			// though the durable seat is already on the target map.
			authorityRoom = passage.intent.Target
			bound, err = d.projection().DeviceSeatBound(ctx, d.node.ID, d.incarnation, authorityRoom, character, next.Session,
				next.Generation, next.ResumeHash)
		}
		if err != nil || !bound {
			return false, err
		}
	}
	if placed.personalWorld != "" {
		valid, _, err := r.store.personalPresence(ctx, placed.personalWorld, authorityRoom, character, next.Session)
		if err != nil || !valid {
			return false, err
		}
	}
	if passage != nil {
		passage.intent.Session, passage.intent.Generation = next.Session, next.Generation
		if finishDeparture {
			passage.intent.DeviceRebound = true
			if err := r.finishPassage(ctx, character, passage); err != nil {
				return false, err
			}
			placed = r.placementOf(character)
		}
	}
	_, err = placed.room.RebindSeatResume(ctx, character, next.ResumeHash)
	placed.takeoverTicket = errors.Is(err, netcode.ErrSeatNotResumable)
	if placed.takeoverTicket {
		var ticket netcode.SeatReservation
		ticket, err = placed.room.RebindSeatTicket(ctx, character, next.ResumeHash)
		if err == nil && passage != nil && passage.committed && passage.target == placed.room {
			passage.ticket = ticket
			passage.grant = r.reservationGrant(passage.grant.Room, r.modes[passage.grant.Room.Mode], character, ticket)
		}
	}
	if errors.Is(err, netcode.ErrSeatNotResumable) || errors.Is(err, netcode.ErrRoomClosed) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	placed.access = admission.AccessState{Session: next.Session, Generation: next.Generation, Valid: true}
	placed.takeoverResumeHash = next.ResumeHash
	r.setPlacement(character, placed)
	return true, nil
}

var errSeatHandoffRecovering = &HTTPError{Status: http.StatusConflict, Code: "seat_recovering", Message: "the seat is recovering on its room host"}

func (a *API) gameRoomHandoff(w http.ResponseWriter, req *http.Request, user Identity) error {
	ctx := req.Context()
	room, character := req.PathValue("room"), req.PathValue("character")
	if !ValidKey(room, 64) || !ValidKey(character, 64) {
		return ErrInvalid
	}
	if d := a.rooms.directory; d != nil {
		location, err := d.projection().LocateSeat(ctx, room, character, user.ID, user.SessionID, checkpointLeaseLagSeconds)
		if err != nil {
			return directoryError(err)
		}
		if location.State == "recovering" {
			return errSeatHandoffRecovering
		}
		if location.Node != nil && location.Node.ID != d.node.ID {
			return a.forward(w, req, *location.Node)
		}
	}
	grant, err := a.rooms.gameRoomHandoff(ctx, room, character, user)
	w.Header().Set("Cache-Control", "no-store")
	return Respond(w, grant, err)
}

func (r *Rooms) gameRoomHandoff(ctx context.Context, room, character string, user Identity) (admission.Grant, error) {
	release, err := r.lockCharacterTransitions(ctx, true, character)
	if err != nil {
		return admission.Grant{}, err
	}
	defer release()
	placed := r.placementOf(character)
	if placed.room == nil || placed.room.Name() != room || placed.account != user.ID || !r.LeaseActive() {
		return admission.Grant{}, ErrNotFound
	}
	if placed.access.Session != user.SessionID {
		changed, err := r.applyDeviceReplacement(ctx, character, placed)
		if err != nil || !changed {
			if err == nil {
				err = ErrNotFound
			}
			return admission.Grant{}, err
		}
		placed = r.placementOf(character)
	}
	if placed.access.Session != user.SessionID || placed.takeoverResumeHash == [32]byte{} {
		return admission.Grant{}, ErrNotFound
	}
	if placed.takeoverTicket {
		ticket, err := placed.room.RebindSeatTicket(ctx, character, placed.takeoverResumeHash)
		if errors.Is(err, netcode.ErrSeatNotResumable) || errors.Is(err, netcode.ErrRoomClosed) {
			return admission.Grant{}, ErrNotFound
		}
		if err != nil {
			return admission.Grant{}, err
		}
		view, err := r.Get(room)
		if err != nil {
			return admission.Grant{}, err
		}
		return r.reservationGrant(view, r.modes[view.Mode], character, ticket), nil
	}
	expires, err := placed.room.RebindSeatResume(ctx, character, placed.takeoverResumeHash)
	if errors.Is(err, netcode.ErrSeatNotResumable) || errors.Is(err, netcode.ErrRoomClosed) {
		return admission.Grant{}, ErrNotFound
	}
	if err != nil {
		return admission.Grant{}, err
	}
	view, err := r.Get(room)
	return admission.Grant{Room: view, Character: character, ExpiresAt: expires, Map: slices.Clone(r.modes[view.Mode].PublicMap),
		AuthorityGeneration: r.recoveryGeneration(view)}, err
}
