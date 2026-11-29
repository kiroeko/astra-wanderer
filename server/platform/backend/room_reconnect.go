package backend

import (
	"context"
	"net/http"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type roomSeatLocation struct {
	State      string              `json:"state"`
	Generation string              `json:"authority_generation,omitempty"`
	Node       *roomdirectory.Node `json:"node,omitempty"`
}

func (r *Rooms) recoveryGeneration(mode Mode) string {
	if r.directory == nil || r.directory.recoveryModes[mode.Key] == "" {
		return ""
	}
	return r.directory.incarnation
}

func (a *API) locateRoomSeat(w http.ResponseWriter, request *http.Request, user Identity) error {
	room, character := request.PathValue("room"), request.PathValue("character")
	if request.URL.RawQuery != "" || !ValidKey(room, 64) || !ValidKey(character, 64) {
		return ErrInvalid
	}
	w.Header().Set("Cache-Control", "no-store")
	location, err := a.store.roomSeatLocation(request.Context(), room, character, user)
	return Respond(w, location, err)
}

func (s *Store) roomSeatLocation(ctx context.Context, room, character string, user Identity) (roomSeatLocation, error) {
	var ready, pending bool
	var generation string
	var node roomdirectory.Node
	// One database view resolves the current authority and fences both full
	// account revocation and a single revoked login. While staging, the endpoint
	// is intentionally omitted even if the caller held the original grant.
	err := s.db.QueryRowContext(ctx, `SELECT r.recovery_ready AND h.lease_until > statement_timestamp(),
		EXISTS (SELECT 1 FROM hosted_room_checkpoints cp WHERE cp.room_id = r.id
			AND cp.holder_incarnation = h.incarnation AND cp.recover_until > statement_timestamp()
			AND (NOT r.recovery_ready OR cp.recover_until >= h.lease_until + $5 * INTERVAL '1 second')
			AND NOT EXISTS (SELECT 1 FROM room_reward_results result WHERE result.room_id = r.id
				AND result.room_epoch = cp.room_epoch AND result.tick > cp.tick)),
		h.incarnation, h.id, h.role, h.api_origin, h.udp_endpoint, h.direct_ip, h.udp_identity
		FROM hosted_seats s JOIN hosted_rooms r ON r.id = s.room_id JOIN room_hosts h ON h.id = r.host_id
		JOIN characters c ON c.id = s.character_id JOIN accounts a ON a.id = c.account_id
		JOIN auth_sessions caller ON caller.id = $4 AND caller.account_id = a.id AND caller.scope = 'game'
		WHERE r.id = $1 AND c.id = $2 AND a.id = $3 AND a.room_access_generation = s.access_generation
		AND a.deletion_requested_at IS NULL AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())
		AND caller.revoked_at IS NULL AND NOT caller.room_access_revoked AND caller.access_expires > statement_timestamp()
		AND (s.access_session_id IS NULL OR s.access_session_id = caller.id)`, room, character, user.ID, user.SessionID, checkpointLeaseLagSeconds).
		Scan(&ready, &pending, &generation, &node.ID, &node.Role, &node.API, &node.UDP, &node.DirectIP, &node.UDPIdentity)
	if IsMissing(err) {
		return roomSeatLocation{}, ErrNotFound
	}
	if err != nil {
		return roomSeatLocation{}, err
	}
	if ready {
		return roomSeatLocation{State: "ready", Generation: generation, Node: &node}, nil
	}
	if pending {
		return roomSeatLocation{State: "recovering"}, nil
	}
	return roomSeatLocation{}, ErrNotFound
}
