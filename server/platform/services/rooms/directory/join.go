package directory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// JoinRoomFilter matches a public room of the requested mode and labels.
// Region is an ordering preference with fallback to the other regions.
type JoinRoomFilter struct {
	Mode   string            `json:"mode"`
	Labels map[string]string `json:"labels,omitempty"`
	Region string            `json:"region,omitempty"`
}

func (filter JoinRoomFilter) Matches(room RoomView) bool {
	return filter.MatchesListing(room.CreateRoom, room.ParentRoom)
}

func (filter JoinRoomFilter) MatchesListing(room CreateRoom, parent string) bool {
	return room.Mode == filter.Mode && parent == "" && !room.Unlisted && MatchesLabels(room.Labels, filter.Labels)
}

func (filter JoinRoomFilter) Key() string {
	// The JSON encoding orders map keys and gives label sets with the same
	// meaning a single key across hosts. A preference does not split this set.
	filter.Region = ""
	data, _ := json.Marshal(filter)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}
