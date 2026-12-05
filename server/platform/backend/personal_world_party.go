package backend

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func (a *API) sharePartyPersonalWorld(w http.ResponseWriter, r *http.Request, user Identity) error {
	mode := a.rooms.modes[r.PathValue("mode")]
	if !mode.PersonalWorld || mode.Parent != "" {
		return ErrNotFound
	}
	var input struct {
		Party string `json:"party_id"`
	}
	if r.URL.RawQuery != "" || ReadJSON(w, r, &input) != nil || !ValidKey(input.Party, 64) {
		return ErrInvalid
	}
	world, err := a.store.sharePartyWorld(r.Context(), user.ID, input.Party, mode)
	return Respond(w, world, err)
}

func (a *API) visitPartyPersonalWorld(w http.ResponseWriter, r *http.Request, user Identity) error {
	mode := a.rooms.modes[r.PathValue("mode")]
	if !mode.PersonalWorld || mode.Parent != "" {
		return ErrNotFound
	}
	var input struct {
		Party     string `json:"party_id"`
		Character string `json:"character_id"`
	}
	if r.URL.RawQuery != "" || ReadJSON(w, r, &input) != nil || !ValidKey(input.Party, 64) || !ValidKey(input.Character, 64) {
		return ErrInvalid
	}
	ctx := r.Context()
	character, err := a.store.Character(ctx, user.ID, input.Character)
	if err != nil {
		return err
	}
	character.roomAccess = roomAccessFor(user)
	world, err := a.store.partyLeaderWorld(ctx, user.ID, input.Party, mode.Key)
	if err != nil {
		return err
	}
	grant, err := a.rooms.joinPersonalWorld(ctx, world, user, character, "", "", nil, false)
	return Respond(w, grant, err)
}

// sharePartyWorld is an explicit owner grant to the current roster. It takes
// the same world lock as individual grants and revocations, and a retry never
// changes the editing rights of players the owner previously granted access.
func (s *Store) sharePartyWorld(ctx context.Context, owner, party string, mode Mode) (PersonalWorld, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (PersonalWorld, error) {
		leader, _, err := lockParty(ctx, tx, party)
		if err != nil {
			return PersonalWorld{}, err
		}
		if leader != owner {
			return PersonalWorld{}, ErrForbidden
		}
		var members int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM party_members WHERE party_id=$1`, party).Scan(&members); err != nil {
			return PersonalWorld{}, err
		}
		if members > mode.Options.Config.MaxPlayers {
			return PersonalWorld{}, netcode.ErrRoomFull
		}
		var saved worlds.Snapshot
		if mode.ProvisionedPersonalWorld {
			saved, err = worlds.ReadOwned(ctx, tx, owner, mode.Key, true)
			err = WorldStateError(err)
		} else {
			saved, err = openPersonalWorld(ctx, tx, owner, mode.Key)
		}
		if err != nil {
			return PersonalWorld{}, err
		}
		world, err := scanPersonalWorld(tx.QueryRowContext(ctx, personalWorldsFor+` AND w.id=$2 FOR UPDATE OF w`, owner, saved.ID))
		if err != nil {
			return PersonalWorld{}, err
		}
		if !world.VisitsOpen {
			return PersonalWorld{}, admission.ErrVisitsClosed
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO personal_world_visitors(world_id,account_id,can_edit)
			SELECT $3, a.id, false FROM party_members m JOIN accounts a ON a.id=m.account_id
			WHERE m.party_id=$2 AND a.id<>$1 AND a.deletion_requested_at IS NULL
			AND (a.banned_until IS NULL OR a.banned_until<=statement_timestamp()) AND `+notBlockedSQL+`
			ON CONFLICT(world_id,account_id) DO NOTHING`, owner, party, world.ID)
		return world, err
	})
}

func (s *Store) partyLeaderWorld(ctx context.Context, account, party, mode string) (PersonalWorld, error) {
	return scanPersonalWorld(s.db.QueryRowContext(ctx, personalWorldsFor+` AND w.mode_key=$3 AND EXISTS (
		SELECT 1 FROM party_members m JOIN parties p ON p.id=m.party_id
		WHERE m.account_id=$1 AND p.id=$2 AND p.leader_id=w.owner_id)
		AND NOT EXISTS (SELECT 1 FROM account_blocks b WHERE (b.blocker_id,b.target_id) IN ((w.owner_id,$1),($1,w.owner_id)))`,
		account, party, mode))
}
