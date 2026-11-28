package backend

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const maxRoomLabels = 8

func validLabelKey(key string) bool { return ValidKey(key, 24) && key == strings.ToLower(key) }

func validLabelKeys(keys []string) bool {
	if len(keys) > maxRoomLabels {
		return false
	}
	used := make(map[string]bool, len(keys))
	for _, key := range keys {
		if !validLabelKey(key) || used[key] {
			return false
		}
		used[key] = true
	}
	return true
}

func (m Mode) validLabels(labels map[string]string) bool {
	if len(labels) > len(m.Labels) {
		return false
	}
	for key, value := range labels {
		if !slices.Contains(m.Labels, key) || !ValidKey(value, 48) {
			return false
		}
	}
	return true
}

func sameRoomRequest(a, b CreateRoom) bool {
	return a.Name == b.Name && a.Mode == b.Mode && a.Unlisted == b.Unlisted && maps.Equal(a.Labels, b.Labels)
}

func matchesLabels(labels, wanted map[string]string) bool {
	for key, value := range wanted {
		if labels[key] != value {
			return false
		}
	}
	return true
}

type roomQuery struct {
	mode, sort              string
	labels                  map[string]string
	limit, offset, minSeats int
}

func readRoomQuery(values url.Values) (roomQuery, error) {
	query := roomQuery{mode: values.Get("mode"), sort: values.Get("sort"), limit: 256, labels: make(map[string]string)}
	if query.mode != "" && !ValidKey(query.mode, 64) {
		return roomQuery{}, ErrInvalid
	}
	switch query.sort {
	case "", "name", "fullest", "emptiest":
	default:
		return roomQuery{}, ErrInvalid
	}
	for key, input := range values {
		if label, ok := strings.CutPrefix(key, "label."); ok {
			if len(input) != 1 || !validLabelKey(label) || !ValidKey(input[0], 48) || len(query.labels) >= maxRoomLabels {
				return roomQuery{}, ErrInvalid
			}
			query.labels[label] = input[0]
		}
	}
	for _, bound := range []struct {
		key      string
		value    *int
		min, max int
	}{{"limit", &query.limit, 1, 256}, {"offset", &query.offset, 0, 100_000}, {"min_seats", &query.minSeats, 0, 64}} {
		if raw, exists := values[bound.key]; exists {
			if len(raw) != 1 {
				return roomQuery{}, ErrInvalid
			}
			value, err := strconv.Atoi(raw[0])
			if err != nil || value < bound.min || value > bound.max {
				return roomQuery{}, ErrInvalid
			}
			*bound.value = value
		}
	}
	return query, nil
}

func occupiedSeats(room RoomView) int { return room.Connected + room.Reserved + room.Reconnecting }

func (r *Rooms) search(ctx context.Context, viewer string, query roomQuery) ([]RoomView, error) {
	if len(query.labels) == 0 && query.sort == "" && query.minSeats == 0 && query.offset == 0 && query.limit == 256 {
		return r.browse(ctx, viewer, query.mode)
	}
	if r.directory != nil {
		return r.directory.search(ctx, viewer, query)
	}
	rooms := r.List(viewer, query.mode, false)
	rooms = slices.DeleteFunc(rooms, func(room RoomView) bool {
		return !matchesLabels(room.Labels, query.labels) ||
			query.minSeats > 0 && (!room.Accepting || room.Capacity-occupiedSeats(room) < query.minSeats)
	})
	slices.SortFunc(rooms, func(a, b RoomView) int {
		var order int
		switch query.sort {
		case "name":
			order = cmp.Compare(a.Name, b.Name)
		case "fullest":
			order = cmp.Compare(occupiedSeats(b), occupiedSeats(a))
		case "emptiest":
			order = cmp.Compare(occupiedSeats(a), occupiedSeats(b))
		}
		if order == 0 {
			order = cmp.Compare(a.ID, b.ID)
		}
		return order
	})
	start := min(query.offset, len(rooms))
	return rooms[start:min(start+query.limit, len(rooms))], nil
}

func roomSearchStatement(user string, query roomQuery) (string, []any) {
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
	if query.mode != "" {
		statement += ` AND r.mode_key = ` + bind(query.mode)
	}
	statement += roomLabelConditions(query.labels, bind)
	if query.minSeats > 0 {
		statement += ` AND (r.snapshot->>'accepting')::boolean AND (r.snapshot->>'capacity')::integer - ` + filled + ` >= ` + bind(query.minSeats)
	}
	statement += ` ORDER BY `
	switch query.sort {
	case "name":
		statement += `(r.snapshot->>'name') COLLATE "C", `
	case "fullest":
		statement += filled + ` DESC, `
	case "emptiest":
		statement += filled + ` ASC, `
	}
	statement += `r.id LIMIT ` + bind(query.limit) + ` OFFSET ` + bind(query.offset)
	return statement, args
}

func roomLabelConditions(labels map[string]string, bind func(any) string) string {
	if len(labels) == 0 {
		return ""
	}
	encoded, _ := json.Marshal(labels)
	return ` AND r.labels @> ` + bind(string(encoded)) + `::jsonb`
}

func (d *roomDirectory) joinCandidateHosts(ctx context.Context, filter JoinRoomFilter) ([]Node, error) {
	args := []any{filter.Mode, d.node.ID}
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	// Restrict the owner set with committed listing data. Only the owner
	// checks capacity, since directory occupancy can lag an expired ticket.
	statement := `SELECT h.id, h.role, h.api_origin, h.udp_endpoint, h.direct_ip, h.udp_identity FROM room_hosts h
		WHERE h.lease_until > statement_timestamp() AND h.accepts_rooms AND EXISTS (
			SELECT 1 FROM hosted_rooms r WHERE r.host_id = h.id AND r.mode_key = $1
				AND NOT r.unlisted AND r.parent_room_id IS NULL` + roomLabelConditions(filter.Labels, bind) +
		`) ORDER BY (h.id = $2) DESC, h.id`
	rows, err := d.store.db.QueryContext(ctx, statement, args...)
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

func (d *roomDirectory) search(ctx context.Context, user string, query roomQuery) ([]RoomView, error) {
	statement, args := roomSearchStatement(user, query)
	rows, err := d.store.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rooms := make([]RoomView, 0)
	for rows.Next() {
		room, err := scanRoom(rows)
		if err != nil {
			return nil, err
		}
		rooms = append(rooms, room)
	}
	return rooms, rows.Err()
}
