package netcode

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"
)

const maxActionBufferTime = 150 * time.Millisecond

// ActionRegistration allows a mode to admit one kind of reliable player action.
// Validate runs on the room tick and must not block or modify the payload.
// It can check the authenticated caller and the shape or bounds of the payload.
// World.Step handles the actions that pass validation.
type ActionRegistration struct {
	Kind uint32
	Name string
	// PayloadBytes lists the exact permitted payload sizes when supplied.
	// A custom validator can impose additional shape or caller constraints.
	PayloadBytes []int
	Validate     func(caller RoomMember, payload []byte) bool
	// BufferTime lets the world request a short wait before applying a command.
	// Zero keeps the action immediate. The room starts the window at receipt.
	BufferTime time.Duration
	// Before can reject the request or return a replacement payload. The
	// platform reruns validation when that payload changes.
	Before func(context.Context, ActionHookRequest, []byte) ([]byte, bool)
	// After receives the committed result on a bounded, best-effort worker.
	After func(context.Context, ActionHookResult)
}

type RoomActionCatalog struct {
	Restricted bool             `json:"restricted"`
	Actions    []RoomActionInfo `json:"actions"`
}

type RoomActionInfo struct {
	Kind         uint32        `json:"kind"`
	Name         string        `json:"name,omitempty"`
	Plugin       string        `json:"plugin,omitempty"`
	PayloadBytes []int         `json:"payload_bytes,omitempty"`
	BufferTime   time.Duration `json:"buffer_time_ns,omitempty"`
}

type registeredAction struct {
	info     RoomActionInfo
	validate func(RoomMember, []byte) bool
	before   func(context.Context, ActionHookRequest, []byte) ([]byte, bool)
	after    func(context.Context, ActionHookResult)
}

func (a registeredAction) accepts(caller RoomMember, payload []byte) bool {
	return (len(a.info.PayloadBytes) == 0 || slices.Contains(a.info.PayloadBytes, len(payload))) &&
		(a.validate == nil || a.validate(caller, payload))
}

func registeredActions(actions []ActionRegistration) (map[uint32]registeredAction, error) {
	if actions == nil {
		return nil, nil
	}
	registry := make(map[uint32]registeredAction, len(actions))
	for _, action := range actions {
		if err := registerAction(registry, action, ""); err != nil {
			return nil, err
		}
	}
	return registry, nil
}

func registerAction(registry map[uint32]registeredAction, action ActionRegistration, plugin string) error {
	if action.Kind == 0 || action.Name != "" && !validRoomName(action.Name) ||
		action.Validate == nil && len(action.PayloadBytes) == 0 || len(action.PayloadBytes) > MaxActionPayload+1 ||
		action.BufferTime < 0 || action.BufferTime > maxActionBufferTime {
		return fmt.Errorf("invalid registration for room action %d", action.Kind)
	}
	if _, exists := registry[action.Kind]; exists {
		return fmt.Errorf("duplicate room action registration %d", action.Kind)
	}
	sizes := slices.Clone(action.PayloadBytes)
	slices.Sort(sizes)
	for i, size := range sizes {
		if size < 0 || size > MaxActionPayload || i > 0 && size == sizes[i-1] {
			return fmt.Errorf("invalid payload size %d for room action %d", size, action.Kind)
		}
	}
	registry[action.Kind] = registeredAction{
		info:     RoomActionInfo{Kind: action.Kind, Name: action.Name, Plugin: plugin, PayloadBytes: sizes, BufferTime: action.BufferTime},
		validate: action.Validate,
		before:   action.Before,
		after:    action.After,
	}
	return nil
}

// ActionCatalog describes the immutable registry for this room instance.
// An unrestricted room delegates unregistered command kinds to its world.
func (r *Room) ActionCatalog() RoomActionCatalog {
	catalog := RoomActionCatalog{Restricted: r.actions != nil, Actions: make([]RoomActionInfo, 0, len(r.actions))}
	for _, kind := range slices.Sorted(maps.Keys(r.actions)) {
		entry := r.actions[kind].info
		entry.PayloadBytes = slices.Clone(entry.PayloadBytes)
		catalog.Actions = append(catalog.Actions, entry)
	}
	return catalog
}
