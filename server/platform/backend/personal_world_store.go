package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type PersonalWorld struct {
	ID          string             `json:"world_id"`
	Owner       string             `json:"owner_id"`
	Mode        string             `json:"mode"`
	Name        string             `json:"name"`
	CanEdit     bool               `json:"can_edit"`
	VisitsOpen  bool               `json:"visits_open"`
	VisitPolicy worlds.VisitPolicy `json:"visit_policy"`
	Temporary   bool               `json:"temporary"`
}

type PersonalPosition = worlds.PersonalPosition

// OwnedPersonalRooms is a trusted route lookup for publishing game-owned
// changes to every live map of an owner's worlds.
func (r *Rooms) OwnedPersonalRooms(ctx context.Context, owner string) ([]roomdirectory.RoomView, error) {
	if r.directory != nil {
		return r.directory.projection().OwnedPersonalRooms(ctx, owner)
	}
	return slices.DeleteFunc(r.List("", "", true), func(room roomdirectory.RoomView) bool {
		return room.Owner != owner || !room.Personal || room.WorldID == ""
	}), nil
}

// PersonalRoom is the authority available to a trusted gameplay commit hook.
// It never derives the durable destination from a player-supplied world ID.
type PersonalRoom struct {
	Store                 *Store
	WorldID, RoomID, Mode string
	RecoveryEnabled       bool
	rooms                 *Rooms
}

// OtherMapParticipants reads the published seats of sibling maps. A permanent
// world's linked maps run on its host. Seat snapshots do not require their
// room loops, directory I/O or the room registry's lifecycle lock.
func (p PersonalRoom) OtherMapParticipants() []string {
	r := p.rooms
	r.personalMapMu.RLock()
	defer r.personalMapMu.RUnlock()
	var participants []string
	for room := range r.personalMaps[p.WorldID] {
		if room.Name() == p.RoomID {
			continue
		}
		for _, member := range room.Members() {
			if member.Actor != 0 && member.State != netcode.MemberReserved {
				participants = append(participants, member.Principal)
			}
		}
	}
	return participants
}

func (r *Rooms) indexPersonalMap(item roomInstance) {
	if !item.definition.Personal || item.worldID == "" || r.modes[item.definition.Mode].IndependentVisitPolicy {
		return
	}
	r.personalMapMu.Lock()
	defer r.personalMapMu.Unlock()
	rooms := r.personalMaps[item.worldID]
	if rooms == nil {
		rooms = make(map[*netcode.Room]struct{})
		r.personalMaps[item.worldID] = rooms
	}
	rooms[item.room] = struct{}{}
}

func (r *Rooms) unindexPersonalMap(item roomInstance) {
	if !item.definition.Personal || item.worldID == "" {
		return
	}
	r.personalMapMu.Lock()
	defer r.personalMapMu.Unlock()
	rooms := r.personalMaps[item.worldID]
	delete(rooms, item.room)
	if len(rooms) == 0 {
		delete(r.personalMaps, item.worldID)
	}
}

func (r *Rooms) preparePersonalWorldOptions(ctx context.Context, mode Mode, options netcode.RoomOptions, world, room string) (netcode.RoomOptions, error) {
	if mode.PreparePersonalRoom == nil {
		return options, nil
	}
	return mode.PreparePersonalRoom(ctx, PersonalRoom{Store: r.store, WorldID: world, RoomID: room, Mode: mode.Key,
		RecoveryEnabled: options.Recovery != nil, rooms: r}, options)
}

func (p PersonalRoom) Fence(ctx context.Context, tx *sql.Tx) error {
	if p.rooms == nil || tx == nil || !p.rooms.LeaseActive() {
		return roomdirectory.ErrUnavailable
	}
	if d := p.rooms.directory; d != nil {
		var room string
		err := tx.QueryRowContext(ctx, `WITH authority AS MATERIALIZED (
			SELECT id FROM room_hosts WHERE id=$4 AND incarnation=$5 AND lease_until > clock_timestamp() FOR SHARE
		) SELECT r.id FROM authority h JOIN hosted_rooms r ON r.host_id=h.id
			WHERE r.id=$1 AND r.world_id=$2 AND r.mode_key=$3 AND r.recovery_ready FOR SHARE OF r`,
			p.RoomID, p.WorldID, p.Mode, d.node.ID, d.incarnation).Scan(&room)
		if IsMissing(err) {
			return roomdirectory.ErrUnavailable
		}
		return err
	}
	view, err := p.rooms.Get(p.RoomID)
	if err != nil || view.WorldID != p.WorldID || view.Mode != p.Mode || !view.Personal {
		return roomdirectory.ErrUnavailable
	}
	return nil
}

func (s *Store) openPersonalWorld(ctx context.Context, owner, mode string) (worlds.Snapshot, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (worlds.Snapshot, error) {
		return openPersonalWorld(ctx, tx, owner, mode)
	})
}

func (r *Rooms) openPersonalWorld(ctx context.Context, owner string, mode Mode) (worlds.Snapshot, error) {
	if !mode.ProvisionedPersonalWorld {
		return r.store.openPersonalWorld(ctx, owner, mode.Key)
	}
	saved, err := worlds.ReadOwned(ctx, r.store.db, owner, mode.Key, true)
	return saved, WorldStateError(err)
}

func openPersonalWorld(ctx context.Context, tx *sql.Tx, owner, mode string) (worlds.Snapshot, error) {
	world, err := worlds.OpenTx(ctx, tx, owner, mode, true, []byte("{}"))
	return world, WorldStateError(err)
}

func scanPersonalWorld(row rowScanner) (PersonalWorld, error) {
	var world PersonalWorld
	err := row.Scan(&world.ID, &world.Owner, &world.Mode, &world.Name, &world.CanEdit, &world.VisitsOpen, &world.VisitPolicy, &world.Temporary)
	if IsMissing(err) {
		return PersonalWorld{}, ErrNotFound
	}
	return world, err
}

const personalWorldsFor = `SELECT w.id,w.owner_id,w.mode_key,o.display_name,(w.owner_id=$1 OR COALESCE(v.can_edit,false)),w.visits_open,w.visit_policy,w.temporary
	FROM world_states w JOIN accounts o ON o.id=w.owner_id
	LEFT JOIN personal_world_visitors v ON v.world_id=w.id AND v.account_id=$1
	WHERE w.personal AND w.retired_at IS NULL AND o.deletion_requested_at IS NULL AND
	(w.owner_id=$1 OR v.account_id IS NOT NULL OR EXISTS (SELECT 1 FROM personal_world_visit_requests g
		WHERE g.world_id=w.id AND g.account_id=$1 AND g.map_key='' AND g.approved_until>statement_timestamp()) OR EXISTS (
		SELECT 1 FROM authorized_personal_world_memberships m JOIN characters c ON c.id=m.character_id
		WHERE m.world_id=w.id AND c.account_id=$1 AND m.visit_map='' AND m.temporary_visit))`

func (s *Store) personalWorld(ctx context.Context, world, account string) (PersonalWorld, error) {
	return scanPersonalWorld(s.db.QueryRowContext(ctx, personalWorldsFor+` AND w.id=$2`, account, world))
}

// readPersonalWorld is metadata used by routes that verify a map policy or a
// held seat explicitly before returning any world data to the caller.
func (s *Store) readPersonalWorld(ctx context.Context, world string) (PersonalWorld, error) {
	return scanPersonalWorld(s.db.QueryRowContext(ctx, `SELECT w.id,w.owner_id,w.mode_key,o.display_name,false,
		w.visits_open,w.visit_policy,w.temporary FROM world_states w JOIN accounts o ON o.id=w.owner_id
		WHERE w.id=$1 AND w.personal AND w.retired_at IS NULL AND o.deletion_requested_at IS NULL`, world))
}

func (s *Store) listPersonalWorlds(ctx context.Context, account string) ([]PersonalWorld, error) {
	rows, err := s.db.QueryContext(ctx, personalWorldsFor+` ORDER BY w.owner_id<>$1,w.owner_id,w.mode_key LIMIT 128`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	worlds := make([]PersonalWorld, 0)
	for rows.Next() {
		world, err := scanPersonalWorld(rows)
		if err != nil {
			return nil, err
		}
		worlds = append(worlds, world)
	}
	return worlds, rows.Err()
}

func canEditWorldTx(ctx context.Context, tx *sql.Tx, world, account, mapKey string) (bool, error) {
	if mapKey != "" {
		return worlds.ReadMapEditPermission(ctx, tx, world, account, mapKey)
	}
	current, err := scanPersonalWorld(tx.QueryRowContext(ctx, personalWorldsFor+` AND w.id=$2`, account, world))
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return current.CanEdit, err
}

type personalReservation struct {
	WorldID     string                   `json:"world_id"`
	Token       string                   `json:"token"`
	RecoverFrom string                   `json:"recover_from,omitempty"`
	Continued   bool                     `json:"continued,omitempty"`
	MapKey      string                   `json:"map_key,omitempty"`
	Position    *worlds.PersonalPosition `json:"position,omitempty"`
}

type worldMembership struct {
	personalReservation
	Room string
}

// HasWorldGuestsTx is used while the game holds the saved world's lock.
func (r *Rooms) HasWorldGuestsTx(ctx context.Context, tx *sql.Tx, world, owner string) (bool, error) {
	if r.directory != nil {
		return roomdirectory.HasWorldGuestsTx(ctx, tx, world, owner)
	}
	for _, placed := range r.placementSnapshot() {
		if placed.personalWorld == world && placed.visitMap == "" && placed.account != owner && placed.room != nil && !placed.room.Closed() {
			return true, nil
		}
	}
	return false, nil
}

func (s *Store) beginPersonalVisit(ctx context.Context, world string, user Identity, character, mapKey string) (worldMembership, error) {
	visit, err := roomdirectory.New(s.db).BeginPersonalVisit(ctx, world, character, user.SessionID, rand.Text(), mapKey, admission.RequireEligibleVisitor)
	return worldMembership{personalReservation: personalReservation{WorldID: visit.World, Token: visit.Token, MapKey: visit.Map},
		Room: visit.Room}, seatError(directoryError(err))
}

func (s *Store) recoverPersonalVisit(ctx context.Context, world string, user Identity, character, oldRoom string) (worldMembership, error) {
	visit, err := roomdirectory.New(s.db).ReadPersonalVisitForRecovery(ctx, world, character, user.SessionID, oldRoom)
	if err != nil {
		return worldMembership{}, directoryError(err)
	}
	return worldMembership{personalReservation: personalReservation{WorldID: visit.World, Token: visit.Token, MapKey: visit.Map, RecoverFrom: oldRoom},
		Room: visit.Room}, nil
}

func (s *Store) validatePersonalReservation(ctx context.Context, proof personalReservation, character Character) error {
	var valid bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM authorized_personal_world_memberships m
		WHERE m.character_id=$1 AND m.world_id=$2 AND m.token=$3 AND m.session_id=$4 AND m.visit_map=$5
		)`, character.ID, proof.WorldID, proof.Token, character.roomAccess.Session, proof.MapKey).Scan(&valid)
	if err == nil && !valid {
		return ErrForbidden
	}
	return err
}

func (r *Rooms) recordPersonalReservation(ctx context.Context, room string, proof personalReservation, character Character, onlineOwner string) error {
	generation := ""
	if r.directory != nil {
		generation = r.directory.incarnation
	}
	query := `UPDATE personal_world_memberships m SET
		previous_room_id=CASE WHEN $5<>'' THEN $5 WHEN m.room_id<>$4 THEN '' ELSE m.previous_room_id END,
		room_id=$4,host_id=$6,host_incarnation=$7,
		recover_until=CASE WHEN $5<>'' THEN m.recover_until END,updated_at=statement_timestamp()
		FROM world_states w WHERE m.character_id=$1 AND m.world_id=$2 AND m.token=$3 AND m.session_id=$8
			AND w.id=m.world_id AND m.visit_map=$9 AND ($5='' OR m.room_id=$5 OR m.previous_room_id=$5)
			AND EXISTS (SELECT 1 FROM authorized_personal_world_memberships v WHERE v.character_id=m.character_id)`
	if onlineOwner != "" {
		query += ` AND EXISTS (SELECT 1 FROM online_game_presence p WHERE p.account_id=w.owner_id AND p.in_game)`
	}
	result, err := r.store.db.ExecContext(ctx, query,
		character.ID, proof.WorldID, proof.Token, room, proof.RecoverFrom, r.node.ID, generation,
		character.roomAccess.Session, proof.MapKey)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		if onlineOwner != "" {
			if err := admission.RequireOnlineOwner(ctx, r.store.db, onlineOwner); err != nil {
				return err
			}
		}
		return ErrForbidden
	}
	return err
}

func (r *Rooms) movePersonalPresence(ctx context.Context, world, source, target, character, session string) error {
	result, err := r.store.db.ExecContext(ctx, `UPDATE personal_world_memberships
		SET previous_room_id=CASE WHEN room_id=$3 THEN $3 ELSE previous_room_id END,room_id=$4,updated_at=statement_timestamp()
		WHERE world_id=$1 AND character_id=$2 AND room_id IN ($3,$4) AND session_id=$5 AND token<>''`,
		world, character, source, target, session)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return ErrForbidden
	}
	return err
}

type worldDeparture = admission.VisitDeparture

func (s *Store) cancelPersonalPresence(ctx context.Context, world, character string, user Identity) (worldDeparture, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (worldDeparture, error) {
		return admission.CancelVisitTx(ctx, tx, world, character, user.ID, user.SessionID)
	})
}

func (s *Store) changePersonalVisitor(ctx context.Context, world, owner, visitor string, edit *bool) ([]worldDeparture, error) {
	return InTx(ctx, s, func(tx *sql.Tx) ([]worldDeparture, error) {
		departures, err := admission.SetVisitorTx(ctx, tx, world, owner, visitor, edit)
		if IsMissing(err) {
			return nil, ErrNotFound
		}
		return departures, err
	})
}

func (s *Store) personalPresence(ctx context.Context, world, room, character, session string) (present, ownerOffline bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT token<>'',ended_by_owner_offline FROM personal_world_memberships
		WHERE character_id=$1 AND world_id=$2 AND room_id=$3 AND session_id=$4`,
		character, world, room, session).Scan(&present, &ownerOffline)
	if IsMissing(err) {
		err = nil
	}
	return
}

func (s *Store) personalPosition(ctx context.Context, world, mode, character string) (*PersonalPosition, error) {
	var point PersonalPosition
	err := s.db.QueryRowContext(ctx, `SELECT x,y,z FROM personal_world_positions
		WHERE world_id=$1 AND mode_key=$2 AND character_id=$3`, world, mode, character).Scan(&point.X, &point.Y, &point.Z)
	if IsMissing(err) {
		return nil, nil
	}
	return &point, err
}

func (r *Rooms) savePersonalPosition(ctx context.Context, room, world, mode, character string, point PersonalPosition) error {
	if d := r.directory; d != nil {
		_, err := d.store.db.ExecContext(ctx, `WITH live AS (
			SELECT s.character_id FROM hosted_seats s JOIN hosted_rooms r ON r.id=s.room_id
			JOIN room_hosts h ON r.host_id=h.id WHERE s.character_id=$1 AND r.id=$2 AND r.world_id=$3
			AND h.id=$4 AND h.incarnation=$5 AND h.lease_until > clock_timestamp() FOR SHARE OF s,r,h
		) INSERT INTO personal_world_positions(world_id,character_id,mode_key,x,y,z)
			SELECT $3,character_id,$6,$7,$8,$9 FROM live ON CONFLICT(world_id,character_id,mode_key)
			DO UPDATE SET x=EXCLUDED.x,y=EXCLUDED.y,z=EXCLUDED.z
			WHERE (personal_world_positions.x,personal_world_positions.y,personal_world_positions.z) IS DISTINCT FROM (EXCLUDED.x,EXCLUDED.y,EXCLUDED.z)`,
			character, room, world, d.node.ID, d.incarnation, mode, point.X, point.Y, point.Z)
		return err
	}
	return worlds.WritePersonalPosition(ctx, r.store.db, world, character, mode, point)
}

// A parent and its children share one admission limit. The root's control
// gate serializes new reservations, while the placement index counts each
// member once even when it transfers between rooms during the check.
func (r *Rooms) checkPersonalCapacity(root roomInstance, character string) error {
	count := 0
	for id, placed := range r.placementSnapshot() {
		if placed.personalWorld != root.worldID {
			continue
		}
		if id == character {
			return nil
		}
		count++
	}
	if count >= root.room.Occupancy().Capacity {
		return netcode.ErrRoomFull
	}
	return nil
}

func (r *Rooms) leaveCancelledPersonalSeat(ctx context.Context, room, character, world string) error {
	if !ValidKey(room, 64) || !ValidKey(character, 64) || !ValidKey(world, 64) {
		return ErrInvalid
	}
	release, err := r.lockCharacterTransitions(ctx, true, character)
	if err != nil {
		return err
	}
	defer release()
	var cancelled bool
	err = r.store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM personal_world_memberships
		WHERE character_id=$1 AND world_id=$2 AND room_id=$3 AND token='')`, character, world, room).Scan(&cancelled)
	if err != nil || !cancelled {
		return err
	}
	err = r.leaveSeat(ctx, room, character, false)
	if errors.Is(err, ErrNotFound) || errors.Is(err, netcode.ErrRoomClosed) {
		return nil
	}
	return err
}
