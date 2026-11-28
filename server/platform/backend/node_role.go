package backend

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
