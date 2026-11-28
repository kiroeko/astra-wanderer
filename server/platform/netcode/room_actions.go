package netcode

import "fmt"

// ActionRegistration allows a mode to admit one kind of reliable player action.
// Validate runs on the room tick and must not block or modify the payload.
// It can check the authenticated caller and the shape or bounds of the payload.
// World.Step handles the actions that pass validation.
type ActionRegistration struct {
	Kind     uint32
	Validate func(caller RoomMember, payload []byte) bool
}

func registeredActions(actions []ActionRegistration) (map[uint32]ActionRegistration, error) {
	if actions == nil {
		return nil, nil
	}
	registry := make(map[uint32]ActionRegistration, len(actions))
	for _, action := range actions {
		if action.Kind == 0 || action.Validate == nil {
			return nil, fmt.Errorf("invalid registration for room action %d", action.Kind)
		}
		if _, exists := registry[action.Kind]; exists {
			return nil, fmt.Errorf("duplicate room action registration %d", action.Kind)
		}
		registry[action.Kind] = action
	}
	return registry, nil
}
