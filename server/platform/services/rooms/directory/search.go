package directory

import (
	"context"
	"encoding/json"
	"maps"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

const MaxRoomLabels = 8

func ValidLabelKey(key string) bool { return keys.Valid(key, 24) && key == strings.ToLower(key) }

func SameRoomRequest(a, b CreateRoom) bool {
	return a.Name == b.Name && a.Mode == b.Mode && a.Unlisted == b.Unlisted &&
		a.Personal == b.Personal && maps.Equal(a.Labels, b.Labels)
}

func MatchesLabels(labels, wanted map[string]string) bool {
	for key, value := range wanted {
		if labels[key] != value {
			return false
		}
	}
	return true
}

type SearchQuery struct {
	Mode, Sort              string
	Labels                  map[string]string
	Limit, Offset, MinSeats int
}

func SearchStatement(user string, query SearchQuery) (string, []any) {
	const filled = `((r.snapshot->>'connected')::integer + (r.snapshot->>'reserved')::integer
		+ (r.snapshot->>'reconnecting')::integer)`
	statement := `SELECT r.snapshot` + discoverableRoom + ` AND r.parent_room_id IS NULL`
	var args []any
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	if user == "" {
		statement += ` AND r.unlisted = FALSE`
	} else {
		statement += ` AND (r.unlisted = FALSE OR r.owner_id = ` + bind(user) + `)`
	}
	if query.Mode != "" {
		statement += ` AND r.mode_key = ` + bind(query.Mode)
	}
	statement += roomLabelConditions(query.Labels, bind)
	if query.MinSeats > 0 {
		statement += ` AND (r.snapshot->>'accepting')::boolean AND (r.snapshot->>'capacity')::integer - ` + filled + ` >= ` + bind(query.MinSeats)
	}
	statement += ` ORDER BY `
	switch query.Sort {
	case "name":
		statement += `(r.snapshot->>'name') COLLATE "C", `
	case "fullest":
		statement += filled + ` DESC, `
	case "emptiest":
		statement += filled + ` ASC, `
	}
	statement += `r.id LIMIT ` + bind(query.Limit) + ` OFFSET ` + bind(query.Offset)
	return statement, args
}

func roomLabelConditions(labels map[string]string, bind func(any) string) string {
	if len(labels) == 0 {
		return ""
	}
	encoded, _ := json.Marshal(labels)
	return ` AND r.labels @> ` + bind(string(encoded)) + `::jsonb`
}

func (r Repository) JoinCandidateHosts(ctx context.Context, local, mode string, labels map[string]string) ([]Node, error) {
	args := []any{mode, local}
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	// Restrict the owner set with committed listing data. Only the owner
	// checks capacity, since directory occupancy can lag an expired ticket.
	statement := `SELECT h.id, h.role, h.api_origin, h.udp_endpoint, h.direct_ip, h.udp_identity FROM room_hosts h
		WHERE h.lease_until > statement_timestamp() AND h.accepts_rooms AND EXISTS (
			SELECT 1 FROM hosted_rooms r WHERE r.host_id = h.id AND r.mode_key = $1
				AND NOT r.unlisted AND r.parent_room_id IS NULL` + roomLabelConditions(labels, bind) +
		`) ORDER BY (h.id = $2) DESC, h.id`
	rows, err := r.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hosts []Node
	for rows.Next() {
		var node Node
		if err := rows.Scan(&node.ID, &node.Role, &node.API, &node.UDP, &node.DirectIP, &node.UDPIdentity); err != nil {
			return nil, err
		}
		hosts = append(hosts, node)
	}
	return hosts, rows.Err()
}

func (r Repository) Search(ctx context.Context, user string, query SearchQuery) ([]RoomView, error) {
	statement, args := SearchStatement(user, query)
	rows, err := r.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rooms := make([]RoomView, 0)
	for rows.Next() {
		room, err := ScanRoom(rows)
		if err != nil {
			return nil, err
		}
		rooms = append(rooms, room)
	}
	return rooms, rows.Err()
}
