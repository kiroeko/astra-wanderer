package admission

import "github.com/kiroeko/astra-wanderer/server/platform/core/netcode"

// LinkedTransfer selects a child mode or the current room's parent. The
// admission callback runs on the source room loop with the final actor and
// transfer data. It must avoid I/O.
type LinkedTransfer struct {
	Mode             string
	PrepareAdmission func(actor netcode.ActorState, transfer, destination []byte) ([]byte, error)
}
