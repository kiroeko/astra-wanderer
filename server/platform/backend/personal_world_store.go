package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type PersonalWorld struct {
	ID      string `json:"world_id"`
	Owner   string `json:"owner_id"`
	Mode    string `json:"mode"`
	Name    string `json:"name"`
	CanEdit bool   `json:"can_edit"`
}

type PersonalPosition struct {
	X, Z int32
}

// PersonalRoom is the authority available to a trusted gameplay commit hook.
// It never derives the durable destination from a player-supplied world ID.
type PersonalRoom struct {
	Store                 *Store
	WorldID, RoomID, Mode string
	RecoveryEnabled       bool
	rooms                 *Rooms
}

func (r *Rooms) preparePersonalWorldOptions(ctx context.Context, mode Mode, options netcode.RoomOptions, world, room string) (netcode.RoomOptions, error) {
	if mode.PreparePersonalRoom == nil {
		return options, nil
	}
	return mode.PreparePersonalRoom(ctx, PersonalRoom{Store: r.store, WorldID: world, RoomID: room, Mode: mode.Key,
		RecoveryEnabled: options.Recovery != nil, rooms: r}, options)
}

func (p PersonalRoom) Fence(ctx context.Context, tx *sql.Tx) error {
	_, err := p.fence(ctx, tx, false)
	return err
}

func (p PersonalRoom) fence(ctx context.Context, tx *sql.Tx, checkpoint bool) (string, error) {
	if p.rooms == nil || tx == nil || !p.rooms.LeaseActive() {
		return "", roomdirectory.ErrUnavailable
	}
	if d := p.rooms.directory; d != nil {
		var owner string
		lock := ` FOR SHARE OF r`
		if checkpoint {
			lock = ` AND r.checkpoint_enabled FOR NO KEY UPDATE OF r`
		}
		err := tx.QueryRowContext(ctx, `WITH authority AS MATERIALIZED (
			SELECT id FROM room_hosts WHERE id=$4 AND incarnation=$5 AND lease_until > clock_timestamp() FOR SHARE
		) SELECT r.owner_id FROM authority h JOIN hosted_rooms r ON r.host_id=h.id
			WHERE r.id=$1 AND r.world_id=$2 AND r.mode_key=$3 AND r.recovery_ready`+lock,
			p.RoomID, p.WorldID, p.Mode, d.node.ID, d.incarnation).Scan(&owner)
		if IsMissing(err) {
			return "", roomdirectory.ErrUnavailable
		}
		return owner, err
	}
	view, err := p.rooms.Get(p.RoomID)
	if err != nil || view.WorldID != p.WorldID || view.Mode != p.Mode || !view.Personal {
		return "", roomdirectory.ErrUnavailable
	}
	return view.Owner, nil
}

func (s *Store) openPersonalWorld(ctx context.Context, owner, mode string) (WorldSnapshot, error) {
	const query = `SELECT ` + worldColumns + ` FROM world_states WHERE owner_id=$1 AND mode_key=$2 AND personal`
	world, err := scanWorld(s.db.QueryRowContext(ctx, query, owner, mode))
	if !errors.Is(err, ErrNotFound) {
		return world, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO world_states(id,owner_id,mode_key,format_version,state_data,personal)
		SELECT $1,id,$3,$4,'{}'::jsonb,true FROM accounts WHERE id=$2 AND deletion_requested_at IS NULL
		ON CONFLICT(owner_id,mode_key) DO NOTHING`, rand.Text(), owner, mode, persistedWorldFormat)
	if err != nil {
		return WorldSnapshot{}, err
	}
	return scanWorld(s.db.QueryRowContext(ctx, query, owner, mode))
}

func scanPersonalWorld(row rowScanner) (PersonalWorld, error) {
	var world PersonalWorld
	err := row.Scan(&world.ID, &world.Owner, &world.Mode, &world.Name, &world.CanEdit)
	if IsMissing(err) {
		return PersonalWorld{}, ErrNotFound
	}
	return world, err
}

const personalWorldsFor = `SELECT w.id,w.owner_id,w.mode_key,o.display_name,(w.owner_id=$1 OR COALESCE(v.can_edit,false))
	FROM world_states w JOIN accounts o ON o.id=w.owner_id
	LEFT JOIN personal_world_visitors v ON v.world_id=w.id AND v.account_id=$1
	WHERE w.personal AND o.deletion_requested_at IS NULL AND (w.owner_id=$1 OR v.account_id IS NOT NULL)`

func (s *Store) personalWorld(ctx context.Context, world, account string) (PersonalWorld, error) {
	return scanPersonalWorld(s.db.QueryRowContext(ctx, personalWorldsFor+` AND w.id=$2`, account, world))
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

func CanEditWorldTx(ctx context.Context, tx *sql.Tx, world, account string) (bool, error) {
	current, err := scanPersonalWorld(tx.QueryRowContext(ctx, personalWorldsFor+` AND w.id=$2`, account, world))
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return current.CanEdit, err
}

type personalReservation struct {
	WorldID     string `json:"world_id"`
	Token       string `json:"token"`
	RecoverFrom string `json:"recover_from,omitempty"`
}

type worldMembership struct {
	personalReservation
	Room string
}

func scanWorldMembership(row rowScanner) (worldMembership, error) {
	var membership worldMembership
	err := row.Scan(&membership.WorldID, &membership.Token, &membership.Room)
	if IsMissing(err) {
		return worldMembership{}, ErrNotFound
	}
	return membership, err
}

const worldMembershipColumns = `world_id,token,room_id`

func (s *Store) beginPersonalVisit(ctx context.Context, world string, user Identity, character string) (worldMembership, error) {
	membership, err := scanWorldMembership(s.db.QueryRowContext(ctx, `INSERT INTO personal_world_memberships
		(character_id,world_id,session_id,token) VALUES($1,$2,$3,$4)
		ON CONFLICT(character_id) DO UPDATE SET
		world_id=EXCLUDED.world_id, session_id=EXCLUDED.session_id,
		token=CASE WHEN personal_world_memberships.world_id=$2 AND personal_world_memberships.session_id=$3 AND personal_world_memberships.token<>''
			THEN personal_world_memberships.token ELSE EXCLUDED.token END,
		room_id=CASE WHEN personal_world_memberships.world_id=$2 AND personal_world_memberships.session_id=$3
			THEN personal_world_memberships.room_id ELSE '' END,
		previous_room_id=CASE WHEN personal_world_memberships.world_id=$2 AND personal_world_memberships.session_id=$3
			THEN personal_world_memberships.previous_room_id ELSE '' END,
		host_id=CASE WHEN personal_world_memberships.world_id=$2 AND personal_world_memberships.session_id=$3
			THEN personal_world_memberships.host_id ELSE '' END,
		host_incarnation=CASE WHEN personal_world_memberships.world_id=$2 AND personal_world_memberships.session_id=$3
			THEN personal_world_memberships.host_incarnation ELSE '' END,
		updated_at=statement_timestamp()
		WHERE (personal_world_memberships.world_id, personal_world_memberships.session_id) = ($2,$3)
		OR NOT EXISTS (SELECT 1 FROM hosted_seats s JOIN hosted_rooms r ON r.id=s.room_id
			JOIN room_hosts h ON h.id=r.host_id
			WHERE s.character_id=$1 AND (h.lease_until > clock_timestamp() OR `+roomdirectory.RoomRetainsCheckpoint+`))
		RETURNING `+worldMembershipColumns, character, world, user.SessionID, rand.Text()))
	if errors.Is(err, ErrNotFound) {
		return worldMembership{}, ErrConflict
	}
	return membership, err
}

func (s *Store) recoverPersonalVisit(ctx context.Context, world string, user Identity, character, oldRoom string) (worldMembership, error) {
	membership, err := scanWorldMembership(s.db.QueryRowContext(ctx, `SELECT `+worldMembershipColumns+`
		FROM personal_world_memberships WHERE character_id=$1 AND world_id=$2 AND session_id=$3
		AND (room_id=$4 OR previous_room_id=$4) AND room_id<>'' AND token<>''`, character, world, user.SessionID, oldRoom))
	if err != nil {
		return worldMembership{}, err
	}
	membership.RecoverFrom = oldRoom
	return membership, nil
}

func (s *Store) validatePersonalReservation(ctx context.Context, proof personalReservation, character Character) error {
	var valid bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM personal_world_memberships m JOIN world_states w ON w.id=m.world_id
		JOIN accounts o ON o.id=w.owner_id
		WHERE m.character_id=$1 AND m.world_id=$2 AND m.token=$3 AND m.session_id=$4 AND w.personal AND
			o.deletion_requested_at IS NULL AND (w.owner_id=$5 OR EXISTS (SELECT 1 FROM personal_world_visitors v
			WHERE v.world_id=w.id AND v.account_id=$5))
		)`, character.ID, proof.WorldID, proof.Token, character.roomAccess.Session, character.AccountID).Scan(&valid)
	if err == nil && !valid {
		return ErrForbidden
	}
	return err
}

func (r *Rooms) recordPersonalReservation(ctx context.Context, room string, proof personalReservation, character Character) error {
	generation := ""
	if r.directory != nil {
		generation = r.directory.incarnation
	}
	result, err := r.store.db.ExecContext(ctx, `UPDATE personal_world_memberships m SET
		previous_room_id=CASE WHEN $5<>'' THEN $5 WHEN m.room_id<>$4 THEN '' ELSE m.previous_room_id END,
		room_id=$4,host_id=$6,host_incarnation=$7,updated_at=statement_timestamp()
		FROM world_states w WHERE m.character_id=$1 AND m.world_id=$2 AND m.token=$3 AND m.session_id=$8
			AND w.id=m.world_id AND w.personal AND ($5='' OR m.room_id=$5 OR m.previous_room_id=$5)
			AND (w.owner_id=$9 OR EXISTS (SELECT 1 FROM personal_world_visitors v WHERE v.world_id=w.id AND v.account_id=$9))`,
		character.ID, proof.WorldID, proof.Token, room, proof.RecoverFrom, r.node.ID, generation,
		character.roomAccess.Session, character.AccountID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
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

type worldDeparture struct{ Room, Character string }

func (s *Store) cancelPersonalPresence(ctx context.Context, world, character string, user Identity) (worldDeparture, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (worldDeparture, error) {
		var departure worldDeparture
		err := tx.QueryRowContext(ctx, `UPDATE personal_world_memberships SET token='',updated_at=statement_timestamp()
			WHERE character_id=$1 AND world_id=$2 AND session_id=$3 RETURNING room_id,character_id`,
			character, world, user.SessionID).Scan(&departure.Room, &departure.Character)
		if IsMissing(err) {
			return worldDeparture{}, nil
		}
		if err != nil {
			return worldDeparture{}, err
		}
		return departure, markRoomAccessChange(ctx, tx, user.ID)
	})
}

func (s *Store) changePersonalVisitor(ctx context.Context, world, owner, visitor string, edit *bool) ([]worldDeparture, error) {
	return InTx(ctx, s, func(tx *sql.Tx) ([]worldDeparture, error) {
		var id string
		err := tx.QueryRowContext(ctx, `SELECT id FROM world_states WHERE id=$1 AND owner_id=$2 AND personal FOR UPDATE`, world, owner).Scan(&id)
		if IsMissing(err) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if edit != nil {
			if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id=$1 AND deletion_requested_at IS NULL`, visitor).Scan(&id); err != nil {
				if IsMissing(err) {
					return nil, ErrNotFound
				}
				return nil, err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO personal_world_visitors(world_id,account_id,can_edit)
				VALUES($1,$2,$3) ON CONFLICT(world_id,account_id) DO UPDATE SET can_edit=EXCLUDED.can_edit`, world, visitor, *edit)
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM personal_world_visitors WHERE world_id=$1 AND account_id=$2`, world, visitor); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
			FROM characters c WHERE m.world_id=$1 AND c.id=m.character_id AND c.account_id=$2
			RETURNING m.room_id,m.character_id`, world, visitor)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var departures []worldDeparture
		for rows.Next() {
			var departure worldDeparture
			if err := rows.Scan(&departure.Room, &departure.Character); err != nil {
				return nil, err
			}
			departures = append(departures, departure)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return departures, markRoomAccessChange(ctx, tx, visitor)
	})
}

func (s *Store) hasPersonalPresence(ctx context.Context, world, room, character, session string) (bool, error) {
	var present bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM personal_world_memberships
		WHERE character_id=$1 AND world_id=$2 AND room_id=$3 AND session_id=$4 AND token<>'')`,
		character, world, room, session).Scan(&present)
	return present, err
}

func (s *Store) personalPosition(ctx context.Context, world, mode, character string) (*PersonalPosition, error) {
	var point PersonalPosition
	err := s.db.QueryRowContext(ctx, `SELECT x,z FROM personal_world_positions
		WHERE world_id=$1 AND mode_key=$2 AND character_id=$3`, world, mode, character).Scan(&point.X, &point.Z)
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
		) INSERT INTO personal_world_positions(world_id,character_id,mode_key,x,z)
			SELECT $3,character_id,$6,$7,$8 FROM live ON CONFLICT(world_id,character_id,mode_key)
			DO UPDATE SET x=EXCLUDED.x,z=EXCLUDED.z
			WHERE (personal_world_positions.x,personal_world_positions.z) IS DISTINCT FROM (EXCLUDED.x,EXCLUDED.z)`,
			character, room, world, d.node.ID, d.incarnation, mode, point.X, point.Z)
		return err
	}
	_, err := r.store.db.ExecContext(ctx, `INSERT INTO personal_world_positions(world_id,character_id,mode_key,x,z)
		VALUES($1,$2,$3,$4,$5) ON CONFLICT(world_id,character_id,mode_key) DO UPDATE SET x=EXCLUDED.x,z=EXCLUDED.z
		WHERE (personal_world_positions.x,personal_world_positions.z) IS DISTINCT FROM (EXCLUDED.x,EXCLUDED.z)`,
		world, character, mode, point.X, point.Z)
	return err
}

// Called with admitMu held. A parent and its children share one admission limit.
func (r *Rooms) checkPersonalCapacity(root roomInstance, character string) error {
	r.mu.RLock()
	var family []*netcode.Room
	for _, item := range r.items {
		if item.worldID == root.worldID && !item.room.Closed() {
			family = append(family, item.room)
		}
	}
	r.mu.RUnlock()
	members := make(map[string]bool)
	for _, room := range family {
		for _, member := range room.Members() {
			members[member.Principal] = true
		}
	}
	if !members[character] && len(members) >= root.room.Occupancy().Capacity {
		return netcode.ErrRoomFull
	}
	return nil
}

func (r *Rooms) leaveCancelledPersonalSeat(ctx context.Context, room, character, world string) error {
	if !ValidKey(room, 64) || !ValidKey(character, 64) || !ValidKey(world, 64) {
		return ErrInvalid
	}
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	var cancelled bool
	err := r.store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM personal_world_memberships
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
