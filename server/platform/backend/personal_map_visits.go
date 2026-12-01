package backend

import (
	"context"
	"database/sql"
	"maps"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func (a *API) listPersonalMaps(w http.ResponseWriter, _ *http.Request, _ Identity) error {
	type mapView struct {
		Key       string `json:"key"`
		Name      string `json:"name"`
		WorldMode string `json:"world_mode"`
	}
	items := make([]mapView, 0)
	for _, key := range slices.Sorted(maps.Keys(a.rooms.modes)) {
		mode := a.rooms.modes[key]
		if mode.IndependentVisitPolicy {
			items = append(items, mapView{Key: key, Name: mode.Name, WorldMode: mode.Parent})
		}
	}
	return Respond(w, items, nil)
}

func (r *Rooms) authorizePersonalRoomRead(ctx context.Context, room directory.RoomView, viewer string) error {
	scope := r.modes[room.Mode].visitScope()
	if scope == "" {
		_, err := r.store.personalWorld(ctx, room.WorldID, viewer)
		return err
	}
	if room.Owner == viewer {
		return nil
	}
	var allowed bool
	err := r.store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM authorized_personal_world_memberships m
		JOIN characters c ON c.id=m.character_id WHERE c.account_id=$1 AND m.world_id=$2 AND m.room_id=$3 AND m.visit_map=$4)`,
		viewer, room.WorldID, room.ID, scope).Scan(&allowed)
	if err == nil && !allowed {
		return ErrNotFound
	}
	return err
}

func (r *Rooms) personalMap(ctx context.Context, worldID, mapKey string) (PersonalWorld, error) {
	if !ValidKey(worldID, 64) || !ValidKey(mapKey, 64) {
		return PersonalWorld{}, ErrInvalid
	}
	mode := r.modes[mapKey]
	if !mode.PersonalWorld || !mode.IndependentVisitPolicy || mode.Parent == "" {
		return PersonalWorld{}, ErrNotFound
	}
	world, err := r.store.readPersonalWorld(ctx, worldID)
	if err != nil {
		return PersonalWorld{}, err
	}
	if mode.Parent != world.Mode || world.Temporary {
		return PersonalWorld{}, ErrNotFound
	}
	return world, nil
}

// VisitPersonalMap checks the map's policy and issues a seat on its own scope.
func (r *Rooms) VisitPersonalMap(ctx context.Context, user Identity, characterKey, worldID, mapKey string) (admission.Grant, error) {
	world, err := r.personalMap(ctx, worldID, mapKey)
	if err != nil {
		return admission.Grant{}, err
	}
	character, err := r.store.Character(ctx, user.ID, characterKey)
	if err != nil {
		return admission.Grant{}, err
	}
	character.roomAccess = roomAccessFor(user)
	return r.joinPersonalWorld(ctx, world, user, character, "", mapKey)
}

func (r *Rooms) EndInterruptedLocalMapVisits(ctx context.Context) error {
	if r.directory != nil || !r.node.Role.AllowsRooms() {
		return nil
	}
	return directory.New(r.store.db).EndInterruptedLocalMapVisits(ctx, r.node.ID)
}

type mapVisitSettings struct {
	WorldID string             `json:"world_id"`
	MapKey  string             `json:"map_key"`
	Policy  worlds.VisitPolicy `json:"policy"`
}

func (a *API) personalMapOwnedBy(r *http.Request, owner string) (PersonalWorld, error) {
	world, err := a.rooms.personalMap(r.Context(), r.PathValue("world"), r.PathValue("map"))
	if err == nil && world.Owner != owner {
		return PersonalWorld{}, ErrNotFound
	}
	return world, err
}

func (a *API) readMapVisitPolicy(w http.ResponseWriter, r *http.Request, user Identity) error {
	world, err := a.personalMapOwnedBy(r, user.ID)
	if err != nil {
		return err
	}
	mapKey := r.PathValue("map")
	policy, err := worlds.ReadMapVisitPolicy(r.Context(), a.store.db, world.ID, mapKey)
	return Respond(w, mapVisitSettings{WorldID: world.ID, MapKey: mapKey, Policy: policy}, err)
}

func (a *API) setMapVisitPolicy(w http.ResponseWriter, r *http.Request, user Identity) error {
	world, err := a.personalMapOwnedBy(r, user.ID)
	if err != nil {
		return err
	}
	var input struct {
		Policy worlds.VisitPolicy `json:"policy"`
	}
	if ReadJSON(w, r, &input) != nil || !input.Policy.ValidForMap() {
		return ErrInvalid
	}
	mapKey, ctx := r.PathValue("map"), r.Context()
	departures, err := InTx(ctx, a.store, func(tx *sql.Tx) ([]worldDeparture, error) {
		return admission.SetMapVisitPolicyTx(ctx, tx, world.ID, user.ID, mapKey, input.Policy)
	})
	if err != nil {
		return visitRequestError(err)
	}
	for _, departure := range departures {
		if err := a.rooms.releaseWorldDeparture(ctx, world.ID, departure); err != nil {
			return err
		}
	}
	return Respond(w, mapVisitSettings{WorldID: world.ID, MapKey: mapKey, Policy: input.Policy}, nil)
}

func (a *API) setMapEditor(w http.ResponseWriter, r *http.Request, user Identity) error {
	world, err := a.personalMapOwnedBy(r, user.ID)
	if err != nil {
		return err
	}
	var input struct {
		CanEdit *bool `json:"can_edit"`
	}
	account := r.PathValue("account")
	if !ValidKey(account, 64) || account == user.ID || ReadJSON(w, r, &input) != nil || input.CanEdit == nil {
		return ErrInvalid
	}
	_, err = InTx(r.Context(), a.store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, admission.SetMapEditorTx(r.Context(), tx, world.ID, user.ID, r.PathValue("map"), account, *input.CanEdit)
	})
	return emptyResponse(w, visitRequestError(err))
}
