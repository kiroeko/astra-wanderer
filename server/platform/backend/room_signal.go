package backend

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type roomSignalRequest struct {
	Name    string `json:"name"`
	Payload []byte `json:"payload,omitempty"`
	TraceID string `json:"trace_id"`
}

type roomSignalReply struct {
	Result  string `json:"result"`
	Payload []byte `json:"payload,omitempty"`
}

// Signal invokes a registered signal on the room's authoritative host.
// Only trusted server code should call it. Cancellation can end the wait after
// the room has already accepted the signal, so a timed-out call is not retried.
func (r *Rooms) Signal(ctx context.Context, id, name string, payload []byte) ([]byte, error) {
	if !ValidKey(id, netcode.MaxRoomNameBytes) || len(name) == 0 || len(name) > netcode.MaxRoomNameBytes ||
		len(payload) > netcode.MaxRoomSignalBytes {
		return nil, netcode.ErrInvalidSignal
	}
	ctx = withOperationTrace(ctx)
	if room, found := r.localRoom(id); found {
		if !r.LeaseActive() {
			return nil, roomdirectory.ErrUnavailable
		}
		slog.DebugContext(ctx, "Dispatch room signal", "room", id, "node", r.node.ID, "trace_id", OperationTraceID(ctx))
		return room.Signal(ctx, name, payload)
	}
	if r.directory == nil {
		return nil, ErrNotFound
	}
	view, err := r.lookup(ctx, id)
	if err != nil {
		return nil, err
	}
	if view.Node.ID == r.node.ID {
		return nil, netcode.ErrRoomClosed
	}
	reply, err := hostCall[roomSignalReply](ctx, r.directory, view.Node, http.MethodPost,
		"/internal/v1/rooms/"+id+"/signals", roomSignalRequest{Name: name, Payload: payload, TraceID: OperationTraceID(ctx)})
	if err != nil {
		return nil, err
	}
	if len(reply.Payload) > netcode.MaxRoomSignalBytes {
		return nil, roomdirectory.ErrUnavailable
	}
	switch reply.Result {
	case "applied":
		return reply.Payload, nil
	case "rejected":
		return reply.Payload, netcode.ErrSignalRejected
	case "unsupported":
		return nil, netcode.ErrSignalUnsupported
	case "invalid":
		return nil, netcode.ErrInvalidSignal
	case "timeout":
		return nil, context.DeadlineExceeded
	default:
		return nil, roomdirectory.ErrUnavailable
	}
}

func (a *API) registerRoomSignalRoute() {
	directory := a.rooms.directory
	if directory == nil || !a.rooms.node.Role.AllowsRooms() {
		return
	}
	a.handle("POST /internal/v1/rooms/{room}/signals", func(w http.ResponseWriter, r *http.Request) error {
		if !directory.authenticated(r) {
			return ErrForbidden
		}
		if !a.rooms.LeaseActive() {
			return roomdirectory.ErrUnavailable
		}
		room, found := a.rooms.localRoom(r.PathValue("room"))
		if !found {
			return netcode.ErrRoomClosed
		}
		var body roomSignalRequest
		if err := ReadJSON(w, r, &body); err != nil {
			return err
		}
		if !validOperationTrace(body.TraceID) {
			return ErrInvalid
		}
		ctx := context.WithValue(r.Context(), operationTraceKey{}, body.TraceID)
		a.logger.DebugContext(ctx, "Dispatch room signal", "room", room.Name(), "node", a.rooms.node.ID, "trace_id", OperationTraceID(ctx))
		payload, err := room.Signal(ctx, body.Name, body.Payload)
		reply := roomSignalReply{Payload: payload}
		switch {
		case err == nil:
			reply.Result = "applied"
		case errors.Is(err, netcode.ErrSignalRejected):
			reply.Result = "rejected"
		case errors.Is(err, netcode.ErrSignalUnsupported):
			reply.Result = "unsupported"
		case errors.Is(err, netcode.ErrInvalidSignal):
			reply.Result = "invalid"
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			reply.Result = "timeout"
		default:
			return err
		}
		return Respond(w, reply, nil)
	})
}
