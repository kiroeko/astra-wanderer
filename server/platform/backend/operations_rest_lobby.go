package backend

import (
	"net/url"
	"strconv"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type RoomListHookInput struct {
	Mode     string            `json:"mode"`
	Sort     string            `json:"sort"`
	Labels   map[string]string `json:"labels"`
	Limit    int               `json:"limit"`
	Offset   int               `json:"offset"`
	MinSeats int               `json:"min_seats"`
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
	}
	for key, value := range input.Labels {
		values.Set("label."+key, value)
	}
	return readRoomQuery(values)
}

type MatchQueueOccupancyView = matchQueueOccupancyView
