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
	PublicOnly              bool
}

func SearchStatement(user string, query SearchQuery) (string, []any) {
	return searchStatement(user, query, roomSearchAnchor{})
}

func searchStatement(user string, query SearchQuery, after roomSearchAnchor) (string, []any) {
	return searchColumns(`r.snapshot`, user, query, after)
}

func searchColumns(columns, user string, query SearchQuery, after roomSearchAnchor) (string, []any) {
	const filled = `((r.snapshot->>'connected')::integer + (r.snapshot->>'reserved')::integer
		+ (r.snapshot->>'reconnecting')::integer)`
	statement := `SELECT ` + columns + discoverableRoom + ` AND r.parent_room_id IS NULL`
	var args []any
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	if user == "" || query.PublicOnly {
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
	if after.ID != "" {
		if query.Sort == "name" {
			statement += ` AND (r.room_name, r.id) > (` + bind(after.Name) + `, ` + bind(after.ID) + `)`
		} else {
			statement += ` AND r.id > ` + bind(after.ID)
		}
	}
	statement += ` ORDER BY `
	switch query.Sort {
	case "name":
		statement += `r.room_name, `
	case "fullest":
		statement += filled + ` DESC, `
	case "emptiest":
		statement += filled + ` ASC, `
	}
	statement += `r.id LIMIT ` + bind(query.Limit)
	if query.Offset != 0 {
		statement += ` OFFSET ` + bind(query.Offset)
	}
	return statement, args
}

func roomLabelConditions(labels map[string]string, bind func(any) string) string {
	if len(labels) == 0 {
		return ""
	}
	encoded, _ := json.Marshal(labels)
	return ` AND r.labels @> ` + bind(string(encoded)) + `::jsonb`
}

func (r Repository) JoinCandidateHosts(ctx context.Context, local, mode, fingerprint string, labels map[string]string, region string, preferFilled bool) ([]Node, error) {
	args := []any{mode, local, fingerprint}
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	eligibleRooms := `FROM hosted_rooms r WHERE r.host_id = h.id AND r.mode_key = $1
		AND r.recovery_ready AND NOT r.unlisted AND r.parent_room_id IS NULL` + roomLabelConditions(labels, bind)
	// A projected empty seat is a ranking hint. The owner checks capacity,
	// including expired reservations that have yet to be reflected here.
	statement := `SELECT h.id, h.role, h.api_origin, h.udp_endpoint, h.direct_ip, h.udp_identity FROM room_hosts h
		WHERE h.lease_until > statement_timestamp() AND h.accepts_rooms AND COALESCE(h.mode_fingerprints ->> $1::text, '') = $3
		AND EXISTS (SELECT 1 ` + eligibleRooms + `) ORDER BY `
	if region != "" {
		statement += `(h.region = ` + bind(region) + `) DESC, `
	}
	if preferFilled {
		const filled = `((r.snapshot->>'connected')::integer + (r.snapshot->>'reserved')::integer + (r.snapshot->>'reconnecting')::integer)`
		statement += `COALESCE((SELECT MAX(` + filled + `) ` + eligibleRooms + `
			AND (r.snapshot->>'accepting')::boolean AND ` + filled + ` < (r.snapshot->>'capacity')::integer), -1) DESC, `
	}
	statement += `(h.id = $2) DESC, h.id`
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
	return r.search(ctx, user, query, roomSearchAnchor{})
}

func (r Repository) search(ctx context.Context, user string, query SearchQuery, after roomSearchAnchor) ([]RoomView, error) {
	statement, args := searchStatement(user, query, after)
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
