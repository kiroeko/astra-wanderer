package combat

import (
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"google.golang.org/protobuf/proto"
)

// WithView attaches the game projection to an actor snapshot.
func WithView(actor netcode.ActorState, view *View) netcode.ActorState {
	// View contains only scalar fields and is always encodable.
	actor.Data, _ = proto.Marshal(view)
	return actor
}

// ReadView reads a projection produced by the authoritative world.
func ReadView(actor netcode.ActorState) *View {
	var view View
	if err := proto.Unmarshal(actor.Data, &view); err != nil {
		return nil
	}
	return &view
}
