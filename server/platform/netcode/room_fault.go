package netcode

import (
	"fmt"
	"runtime/debug"
)

// RoomPanicError records a panic at a room ownership boundary. Its value and
// stack are for server diagnostics. Peers receive the ordinary room-closed code.
type RoomPanicError struct {
	Operation string
	Tick      Tick // Zero when no simulation tick is associated with the failure.
	Value     any
	Stack     []byte
}

func (e *RoomPanicError) Error() string {
	if e.Tick != 0 {
		return fmt.Sprintf("%s panicked at tick %d: %v", e.Operation, e.Tick, e.Value)
	}
	return fmt.Sprintf("%s panicked: %v", e.Operation, e.Value)
}

func (e *RoomPanicError) Unwrap() error {
	cause, _ := e.Value.(error)
	return cause
}

// The operation is read at recovery time so a single defer covers one owner's
// sequential work without adding a separate guard to every visibility lookup.
func recoverRoomPanic(err *error, operation *string, tick Tick) {
	if value := recover(); value != nil {
		*err = &RoomPanicError{Operation: *operation, Tick: tick, Value: value, Stack: debug.Stack()}
	}
}

func closeWorld(world World) (err error) {
	operation := "close world"
	defer recoverRoomPanic(&err, &operation, 0)
	return world.Close()
}
