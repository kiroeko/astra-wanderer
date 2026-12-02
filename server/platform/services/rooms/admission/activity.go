package admission

import (
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// ActivityInstance is the local authority's view for a host-owned exit job.
// The session identifies the held seat and carries no bearer credential.
type ActivityInstance struct {
	EntryDeadline time.Time
	Members       []ActivitySeat
}

type ActivitySeat struct {
	Account, Character, Session string
	Actor                       netcode.ActorState
	Connected                   bool
}
