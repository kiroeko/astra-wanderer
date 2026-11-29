package rooms

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type RoomListHookInput struct {
	Mode       string            `json:"mode"`
	Sort       string            `json:"sort"`
	Labels     map[string]string `json:"labels"`
	Limit      int               `json:"limit"`
	Offset     int               `json:"offset"`
	MinSeats   int               `json:"min_seats"`
	PublicOnly bool              `json:"public_only"`
}

type RoomPageHookInput struct {
	Mode     string            `json:"mode"`
	Sort     string            `json:"sort"`
	Labels   map[string]string `json:"labels"`
	Limit    int               `json:"limit"`
	MinSeats int               `json:"min_seats"`
	After    string            `json:"after"`
}

func (input RoomPageHookInput) query() (roomdirectory.SearchQuery, error) {
	return (RoomListHookInput{Mode: input.Mode, Sort: input.Sort, Labels: input.Labels, Limit: input.Limit, MinSeats: input.MinSeats}).query()
}

type RoomLookupHookInput struct {
	IDs []string `json:"ids"`
}

type RoomTargetHookInput struct {
	RoomID string `json:"room_id"`
}

func (input RoomListHookInput) query() (roomdirectory.SearchQuery, error) {
	values := url.Values{
		"mode": {input.Mode}, "sort": {input.Sort}, "limit": {strconv.Itoa(input.Limit)},
		"offset": {strconv.Itoa(input.Offset)}, "min_seats": {strconv.Itoa(input.MinSeats)},
		"public_only": {strconv.FormatBool(input.PublicOnly)},
	}
	for key, value := range input.Labels {
		values.Set("label."+key, value)
	}
	return ReadSearchQuery(values)
}

func ReadSearchQuery(values url.Values) (roomdirectory.SearchQuery, error) {
	query := roomdirectory.SearchQuery{Mode: values.Get("mode"), Sort: values.Get("sort"), Limit: 256, Labels: make(map[string]string)}
	if query.Mode != "" && !keys.Valid(query.Mode, 64) {
		return roomdirectory.SearchQuery{}, httpjson.ErrInvalid
	}
	switch query.Sort {
	case "", "name", "fullest", "emptiest":
	case "id":
		query.Sort = ""
	default:
		return roomdirectory.SearchQuery{}, httpjson.ErrInvalid
	}
	for key, input := range values {
		if label, ok := strings.CutPrefix(key, "label."); ok {
			if len(input) != 1 || !roomdirectory.ValidLabelKey(label) || !keys.Valid(input[0], 48) || len(query.Labels) >= roomdirectory.MaxRoomLabels {
				return roomdirectory.SearchQuery{}, httpjson.ErrInvalid
			}
			query.Labels[label] = input[0]
		}
	}
	for _, bound := range []struct {
		key      string
		value    *int
		min, max int
	}{{"limit", &query.Limit, 1, 256}, {"offset", &query.Offset, 0, 100_000}, {"min_seats", &query.MinSeats, 0, 64}} {
		if raw, exists := values[bound.key]; exists {
			if len(raw) != 1 {
				return roomdirectory.SearchQuery{}, httpjson.ErrInvalid
			}
			value, err := strconv.Atoi(raw[0])
			if err != nil || value < bound.min || value > bound.max {
				return roomdirectory.SearchQuery{}, httpjson.ErrInvalid
			}
			*bound.value = value
		}
	}
	if raw, exists := values["public_only"]; exists {
		if len(raw) != 1 || raw[0] != "true" && raw[0] != "false" {
			return roomdirectory.SearchQuery{}, httpjson.ErrInvalid
		}
		query.PublicOnly = raw[0] == "true"
	}
	return query, nil
}
