package combat

import "github.com/kiroeko/astra-wanderer/server/platform/core/netcode"

// FirstGuardActor starts the Actor ID range reserved for authored encounter guards.
const FirstGuardActor = netcode.ActorID(1 << 31)
