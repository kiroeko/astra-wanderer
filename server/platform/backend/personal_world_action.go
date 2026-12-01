package backend

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// LockPersonalMemberCharacter checks the placement, world access and seat,
// then locks the owned character for the caller's gameplay transaction.
func (r *Rooms) LockPersonalMemberCharacter(ctx context.Context, tx *sql.Tx, member MemberRoom, caller Identity, character string) (Character, error) {
	if !member.Room.Personal || caller.ID == "" || caller.SessionID == "" {
		return Character{}, ErrForbidden
	}
	if err := r.fenceMemberRoom(ctx, tx, member); err != nil {
		return Character{}, err
	}
	if err := r.lockMemberAccessTx(ctx, tx, member, caller, character); err != nil {
		return Character{}, err
	}
	var world string
	err := tx.QueryRowContext(ctx, `SELECT id FROM world_states WHERE id=$1 AND personal AND retired_at IS NULL FOR SHARE`, member.Room.WorldID).Scan(&world)
	if IsMissing(err) {
		return Character{}, ErrForbidden
	}
	if err != nil {
		return Character{}, err
	}
	if err := r.requirePersonalMemberTx(ctx, tx, member, caller, character); err != nil {
		return Character{}, err
	}
	return LockCharacterInTx(ctx, tx, caller.ID, character)
}

// requirePersonalMemberTx is used by writes that already locked the room and world.
func (r *Rooms) requirePersonalMemberTx(ctx context.Context, tx *sql.Tx, member MemberRoom, caller Identity, character string) error {
	if !member.Room.Personal || caller.ID == "" || caller.SessionID == "" {
		return ErrForbidden
	}
	personal := PersonalRoom{RoomID: member.Room.ID, WorldID: member.Room.WorldID, rooms: r}
	members, err := personal.activeMembers(ctx, tx, []string{character}, caller, true)
	if err == nil && !members[character] {
		return ErrForbidden
	}
	if err != nil {
		return err
	}
	return member.checkSeat()
}

// CheckPersonalMember checks an authenticated read against the current visit.
func (r *Rooms) CheckPersonalMember(ctx context.Context, member MemberRoom, caller Identity, character string) error {
	if !member.Room.Personal || caller.ID == "" || caller.SessionID == "" {
		return ErrForbidden
	}
	personal := PersonalRoom{RoomID: member.Room.ID, WorldID: member.Room.WorldID, rooms: r}
	members, err := personal.activeMembers(ctx, r.store.db, []string{character}, caller, false)
	if err == nil && !members[character] {
		return ErrForbidden
	}
	if err != nil {
		return err
	}
	return member.checkSeat()
}

// LeavePersonalMember releases the live visit owned by this game session.
func (r *Rooms) LeavePersonalMember(ctx context.Context, room string, caller Identity, character string, actor netcode.ActorID, revision uint32) error {
	release, err := r.lockCharacterTransitions(ctx, true, character)
	if err != nil {
		return err
	}
	defer release()
	member, err := r.memberRoom(room, caller.ID, character)
	if err != nil {
		return err
	}
	if !member.HasActor || member.Actor.ID != actor || member.Actor.MotionRevision != revision {
		return ErrConflict
	}
	if err := r.CheckPersonalMember(ctx, member, caller, character); err != nil {
		return err
	}
	return r.leaveSeat(ctx, room, character, true)
}

// ActiveContributors resolves current combat participation after the caller
// fences the host and locks the world. Read-only visitors can participate.
func (p PersonalRoom) ActiveContributors(ctx context.Context, tx *sql.Tx, characters []string) (map[string]bool, error) {
	return p.activeMembers(ctx, tx, characters, Identity{}, true)
}

type personalMemberQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (p PersonalRoom) activeMembers(ctx context.Context, db personalMemberQuery, characters []string, caller Identity, lock bool) (map[string]bool, error) {
	if p.rooms == nil {
		return nil, ErrForbidden
	}
	generation := ""
	if p.rooms.directory != nil {
		generation = p.rooms.directory.incarnation
	}
	query := `SELECT c.id FROM personal_world_memberships m
		JOIN world_states w ON w.id=m.world_id
		JOIN characters c ON c.id=m.character_id
		JOIN accounts o ON o.id=w.owner_id
		WHERE m.world_id=$1 AND m.room_id=$2 AND m.host_id=$3 AND m.host_incarnation=$4
			AND m.token<>'' AND m.character_id=ANY($5::varchar[]) AND w.personal AND w.retired_at IS NULL AND o.deletion_requested_at IS NULL
			AND ($6='' OR (c.account_id=$6 AND m.session_id=$7))
			AND (w.owner_id=c.account_id OR (w.visits_open AND (m.visit_approved_until IS NOT NULL OR EXISTS (
				SELECT 1 FROM personal_world_visitors v WHERE v.world_id=w.id AND v.account_id=c.account_id))))
		ORDER BY m.character_id`
	if lock {
		query += ` FOR SHARE OF m`
	}
	rows, err := db.QueryContext(ctx, query, p.WorldID, p.RoomID, p.rooms.node.ID, generation, characters, caller.ID, caller.SessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := make(map[string]bool, len(characters))
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		members[id] = true
	}
	return members, rows.Err()
}
