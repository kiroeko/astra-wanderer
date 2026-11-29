package admission

import (
	"encoding/json"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// Player-initiated grants are bound to the requesting game session. A match
// may also grant access on behalf of a party member, outside any one session.
// A saved generation fences delayed allocations from before a full revocation.
type AccessRef struct {
	Session    string `json:"session_id,omitempty"`
	Generation *int64 `json:"generation,omitempty"`
}

type Member struct {
	Account    string     `json:"account_id"`
	Character  string     `json:"character_id"`
	RoomAccess *AccessRef `json:"room_access,omitempty"`
}

type Grant struct {
	Room                roomdirectory.RoomView `json:"room"`
	Character           string                 `json:"character_id"`
	Ticket              string                 `json:"ticket"`
	ExpiresAt           time.Time              `json:"expires_at"`
	Map                 json.RawMessage        `json:"map,omitempty"`
	AuthorityGeneration string                 `json:"authority_generation,omitempty"`
}
