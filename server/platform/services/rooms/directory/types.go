package directory

// NodeRole controls which work a cluster process performs locally. Every role
// can serve the HTTP entry point and route requests to authoritative rooms.
type NodeRole string

const (
	NodeCombined   NodeRole = "combined"
	NodeMatchmaker NodeRole = "matchmaker"
	NodeRoom       NodeRole = "room"
)

func (r NodeRole) Valid() bool {
	return r == NodeCombined || r == NodeMatchmaker || r == NodeRoom
}

func (r NodeRole) AllowsRooms() bool {
	return r == "" || r == NodeCombined || r == NodeRoom
}

func (r NodeRole) AllowsMatching() bool {
	return r == "" || r == NodeCombined || r == NodeMatchmaker
}

type Node struct {
	ID          string   `json:"id"`
	Role        NodeRole `json:"role"`
	API         string   `json:"api"`
	UDP         string   `json:"udp,omitempty"`
	DirectIP    bool     `json:"direct_ip"`
	UDPIdentity string   `json:"udp_identity,omitempty"`
}

type CreateRoom struct {
	Name     string            `json:"name"`
	Mode     string            `json:"mode"`
	Unlisted bool              `json:"unlisted"`
	Personal bool              `json:"personal,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
}

type RoomView struct {
	ID string `json:"id"`
	CreateRoom
	Owner              string `json:"owner"`
	ParentRoom         string `json:"parent_room_id,omitempty"`
	WorldID            string `json:"world_id,omitempty"`
	Node               Node   `json:"node"`
	Capacity           int    `json:"capacity"`
	Connected          int    `json:"connected"`
	Reconnecting       int    `json:"reconnecting"`
	Reserved           int    `json:"reserved"`
	Accepting          bool   `json:"accepting"`
	ReservationSeconds int    `json:"reservation_seconds"`
}

type ModeView struct {
	Key               string              `json:"key"`
	Capacity          int                 `json:"capacity"`
	Name              string              `json:"name,omitempty"`
	Labels            []string            `json:"labels,omitempty"`
	NumericProperties []string            `json:"numeric_properties,omitempty"`
	StringProperties  map[string][]string `json:"string_properties,omitempty"`
	Ranked            bool                `json:"ranked,omitempty"`
	PersonalWorld     bool                `json:"personal_world,omitempty"`
}
