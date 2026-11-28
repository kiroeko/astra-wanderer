package backend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/gameplay/combat"
	"github.com/kiroeko/astra-wanderer/server/gameplay/exploration"
	"github.com/kiroeko/astra-wanderer/server/netcode"
)

var errInteractionOutOfRange = errors.New("exploration interaction is unavailable at the current position")

type passageReceipt struct {
	from, portal, request string
	grant                 JoinGrant
	committed             bool
}

// Called with admitMu held.
func (r *Rooms) connectedPlacement(room, account, character string) (placement, error) {
	placed := r.placements[character]
	if placed.room == nil || placed.room.Name() != room || placed.account != account {
		return placement{}, ErrForbidden
	}
	if !r.LeaseActive() {
		return placement{}, errHostUnavailable
	}
	if !slices.ContainsFunc(placed.room.Members(), func(member netcode.RoomMember) bool {
		return member.Principal == character && member.State == netcode.MemberConnected
	}) {
		return placement{}, ErrForbidden
	}
	return placed, nil
}

// The last completed tick supplies the authoritative actor position.
func (r *Rooms) explorationActor(room, account, character string) (placement, netcode.ActorState, error) {
	placed, err := r.connectedPlacement(room, account, character)
	if err != nil {
		return placement{}, netcode.ActorState{}, err
	}
	if placed.progress == nil {
		return placement{}, netcode.ActorState{}, ErrForbidden
	}
	state, found := placed.progress.actor.Latest()
	if !found {
		return placement{}, netcode.ActorState{}, ErrForbidden
	}
	return placed, state, nil
}

// Authorize the interaction against the latest published actor state. Once
// accepted, its private database transaction can run independently of room admission.
func (r *Rooms) lootInteraction(room, account, character string) (lootLocation, netcode.ActorState, netcode.RecordGrid, error) {
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	_, actor, err := r.explorationActor(room, account, character)
	if err != nil {
		return lootLocation{}, actor, netcode.RecordGrid{}, err
	}
	view, err := r.Get(room)
	if err != nil {
		return lootLocation{}, actor, netcode.RecordGrid{}, err
	}
	layout := r.modes[view.Mode].Layout
	if layout == nil {
		return lootLocation{}, actor, netcode.RecordGrid{}, ErrNotFound
	}
	return lootLocation{room: room, mapKey: layout.Key, localLive: r.liveLootSource}, actor, layout.InterestGrid(), nil
}

func (r *Rooms) liveLootSource(id string) bool {
	source, ok := r.network.Room(id)
	return ok && !source.Closed()
}

func (r *Rooms) explorationStatus(ctx context.Context, room, account, character string) (ExplorationStatus, error) {
	place, actor, grid, err := r.lootInteraction(room, account, character)
	if err != nil {
		return ExplorationStatus{}, err
	}
	profile, err := r.store.Character(ctx, account, character)
	if err != nil {
		return ExplorationStatus{}, err
	}
	return r.store.nearbyLoot(ctx, place, profile, actor, grid)
}

func (r *Rooms) collect(ctx context.Context, room, account, character, drop string) (PickupReceipt, error) {
	place, actor, grid, err := r.lootInteraction(room, account, character)
	if err != nil {
		return PickupReceipt{}, err
	}
	return r.store.pickUp(ctx, place, account, character, drop, actor, grid)
}

func (r *Rooms) traverse(ctx context.Context, from, account, character, key, request string) (JoinGrant, error) {
	if !validKey(character, 64) || !validKey(key, 64) || !validKey(request, 96) {
		return JoinGrant{}, ErrInvalid
	}
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	placed := r.placements[character]
	if placed.account == account && placed.passage != nil && placed.passage.request == request {
		past := placed.passage
		if past.from != from || past.portal != key || time.Now().After(past.grant.ExpiresAt) {
			return JoinGrant{}, ErrConflict
		}
		return past.grant, r.finishPassage(ctx, character, past)
	}
	placed, actor, err := r.explorationActor(from, account, character)
	if err != nil {
		return JoinGrant{}, err
	}
	source, err := r.Get(from)
	if err != nil {
		return JoinGrant{}, err
	}
	layout := r.modes[source.Mode].Layout
	if layout == nil {
		return JoinGrant{}, ErrNotFound
	}
	portal, err := reachablePortal(layout, key, actor)
	if err != nil {
		return JoinGrant{}, err
	}
	if r.Draining() {
		return JoinGrant{}, netcode.ErrRoomLocked
	}
	destination, err := r.portalRoom(ctx, source, portal)
	if err != nil {
		return JoinGrant{}, err
	}
	return r.beginPassage(ctx, placed, destination, character, key, request, portal.Arrival)
}

func reachablePortal(layout *exploration.Layout, key string, actor netcode.ActorState) (exploration.Portal, error) {
	portal, found := layout.Portal(key)
	if !found {
		return exploration.Portal{}, ErrNotFound
	}
	// Authored expedition portals are published in space zero.
	grid := layout.RecordGrid
	if actor.Health <= 0 || grid == nil || !grid.InView(actor, 0, portal.Position.X, portal.Position.Z) ||
		!within(portal.Position, actor, portal.Radius) {
		return exploration.Portal{}, errInteractionOutOfRange
	}
	return portal, nil
}

func (r *Rooms) portalRoom(ctx context.Context, source RoomView, portal exploration.Portal) (RoomView, error) {
	if source.ParentRoom != "" {
		parent, err := r.Get(source.ParentRoom)
		if err == nil && parent.Mode != portal.Destination {
			return RoomView{}, ErrConflict
		}
		return parent, err
	}
	layout := r.modes[portal.Destination].Layout
	if layout == nil || layout.Parent != source.Mode {
		return RoomView{}, ErrInvalid
	}
	return r.createRoom(ctx, source.Owner, CreateRoom{Name: layout.Name, Mode: layout.Key, Unlisted: true}, "", false, source.ID)
}

func (r *Rooms) beginPassage(ctx context.Context, source placement, destination RoomView, character, key, request string,
	arrival exploration.Point) (JoinGrant, error) {
	target, found := r.network.Room(destination.ID)
	if !found {
		return JoinGrant{}, ErrNotFound
	}
	if err := r.checkpoint(ctx, source); err != nil {
		return JoinGrant{}, err
	}
	profile, err := r.store.Character(ctx, source.account, character)
	if err != nil {
		return JoinGrant{}, err
	}
	mode := r.modes[destination.Mode]
	data, err := mode.actorData(profile)
	if err != nil {
		return JoinGrant{}, err
	}
	var actorProfile combat.PlayerProfile
	if err := json.Unmarshal(data, &actorProfile); err != nil {
		return JoinGrant{}, err
	}
	actorProfile.Spawn = &arrival
	data, err = json.Marshal(actorProfile)
	if err != nil {
		return JoinGrant{}, err
	}
	checkpoint := new(netcode.ActorCheckpoint)
	reserved, err := target.ReserveSeats(ctx, []netcode.Admission{
		{Principal: character, ActorData: data, Checkpoint: checkpoint},
	}, reservationTTL)
	if err != nil {
		return JoinGrant{}, err
	}
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := source.room.Leave(work, character); err != nil {
		return JoinGrant{}, errors.Join(err, target.Leave(work, character))
	}
	occupancy := target.Occupancy()
	destination.Reserved, destination.Connected, destination.Reconnecting = occupancy.Reserved, occupancy.Connected, occupancy.Reconnecting
	grant := JoinGrant{Room: destination, Character: character,
		Ticket: base64.RawURLEncoding.EncodeToString(reserved[0].Ticket[:]), ExpiresAt: reserved[0].ExpiresAt,
		Map: mode.Layout.View()}
	passage := &passageReceipt{from: source.room.Name(), portal: key, request: request, grant: grant}
	r.placements[character] = placement{room: target, account: source.account, passage: passage,
		progress: &characterProgress{character: profile, actor: checkpoint, capture: mode.Checkpoint,
			nextSave: time.Now().Add(checkpointInterval)}}
	return grant, r.finishPassage(work, character, passage)
}

func (r *Rooms) finishPassage(ctx context.Context, character string, passage *passageReceipt) error {
	if passage.committed {
		return nil
	}
	if r.directory != nil {
		if err := r.directory.moveSeat(ctx, character, passage.from, passage.grant.Room.ID); err != nil {
			return err
		}
	}
	passage.committed = true
	return nil
}

func (d *roomDirectory) moveSeat(ctx context.Context, character, from, to string) error {
	result, err := d.store.db.ExecContext(ctx, `UPDATE hosted_seats s
		JOIN hosted_rooms src ON src.id = s.room_id
		JOIN hosted_rooms dest ON dest.id = ? AND dest.host_id = src.host_id
		JOIN room_hosts h ON h.id = src.host_id
		SET s.room_id = dest.id WHERE s.character_id = ? AND src.id = ? AND h.id = ? AND h.incarnation = ?
		AND h.lease_until > UTC_TIMESTAMP(6)`, to, character, from, d.node.ID, d.incarnation)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 1 {
		return err
	}
	// A previous UPDATE may have committed while its response was interrupted.
	held, err := d.hasSeat(ctx, to, character)
	if err != nil {
		return err
	}
	if !held {
		return ErrConflict
	}
	return nil
}
