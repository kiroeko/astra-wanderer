package backend

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"
)

type roomControlResolution struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
}

type pendingRoomControl struct {
	roomControlReceipt
	RequestedBy string                `json:"requested_by"`
	Previous    roomControlPolicyView `json:"previous"`
	Update      roomPolicyUpdate      `json:"update"`
}

func (a *API) registerRoomControlRecovery() {
	a.operator("GET /v1/admin/rooms/{room}/pending-control", "rooms.resolve", a.operatorPendingRoomControl)
	a.operator("POST /v1/admin/rooms/{room}/control-operations/{operation}/resolution", "rooms.resolve", a.operatorResolveRoomControl)
}

func (a *API) requireRoomControlResolution(ctx context.Context, tx *sql.Tx, actor Identity, kind string) error {
	permissions := append([]string{"rooms.read", "rooms.resolve"}, roomControlPermissions(kind)...)
	return requireOperatorPermissions(ctx, tx, actor, permissions...)
}

func (a *API) operatorPendingRoomControl(w http.ResponseWriter, request *http.Request, actor Identity) error {
	room := request.PathValue("room")
	if !ValidKey(room, 64) || request.URL.RawQuery != "" {
		return ErrInvalid
	}
	ctx := request.Context()
	result, err := InTx(ctx, a.store, func(tx *sql.Tx) (*pendingRoomControl, error) {
		if err := requireOperatorPermissions(ctx, tx, actor, "rooms.read", "rooms.resolve"); err != nil {
			return nil, err
		}
		query := `SELECT ` + roomControlColumns + ` FROM room_control_operations
			WHERE room_id = $1 AND applied_room IS NULL AND NOT cancelled AND authority = `
		if a.rooms.directory != nil {
			query += `(SELECT h.incarnation FROM hosted_rooms r JOIN room_hosts h ON h.id = r.host_id
				WHERE r.id = $1 AND h.lease_until > statement_timestamp() AND r.recovery_ready)`
		} else {
			if _, err := a.rooms.Get(room); err != nil {
				return nil, err
			}
			query += `''`
		}
		record, err := scanRoomControl(tx.QueryRowContext(ctx, query, room))
		if IsMissing(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if err := requireOperatorPermissions(ctx, tx, actor, roomControlPermissions(record.Kind)...); err != nil {
			return nil, err
		}
		return &pendingRoomControl{record.roomControlReceipt, record.actor, record.previous, record.input}, nil
	})
	return Respond(w, struct {
		Operation *pendingRoomControl `json:"operation"`
	}{result}, err)
}

func readRoomControlByID(ctx context.Context, db rowQuery, room, id string) (roomControlRecord, error) {
	record, err := scanRoomControl(db.QueryRowContext(ctx, `SELECT `+roomControlColumns+` FROM room_control_operations
		WHERE room_id = $1 AND operation_id = $2`, room, id))
	if IsMissing(err) {
		return record, ErrNotFound
	}
	return record, err
}

func (a *API) operatorResolveRoomControl(w http.ResponseWriter, request *http.Request, actor Identity) error {
	room, id := request.PathValue("room"), request.PathValue("operation")
	if !ValidKey(room, 64) || !ValidKey(id, 64) || request.URL.RawQuery != "" {
		return ErrInvalid
	}
	ctx := request.Context()
	record, err := InTx(ctx, a.store, func(tx *sql.Tx) (roomControlRecord, error) {
		record, err := readRoomControlByID(ctx, tx, room, id)
		if err != nil {
			return roomControlRecord{}, err
		}
		return record, a.requireRoomControlResolution(ctx, tx, actor, record.Kind)
	})
	if err != nil {
		return err
	}
	// Route before decoding. Forwarding uses the original request body.
	if record.Status == roomControlPending {
		if forwarded, err := a.routeOperatorRoom(w, request, room); forwarded || err != nil {
			return err
		}
	}
	var resolution roomControlResolution
	if err := ReadJSON(w, request, &resolution); err != nil {
		return err
	}
	resolution.Reason = strings.TrimSpace(resolution.Reason)
	if resolution.Action != "apply" && resolution.Action != "cancel" || !validOperatorReason(resolution.Reason) {
		return ErrInvalid
	}
	if record.Status != roomControlPending {
		return respondRoomControlResolution(w, record, resolution)
	}

	_, token, _ := strings.Cut(request.Header.Get("Authorization"), " ")
	access, valid := tokenHash(token)
	if !valid {
		return ErrUnauthorized
	}
	release, err := a.rooms.lockRoomControl(ctx, room)
	if err != nil {
		return err
	}
	defer release()
	record, err = readRoomControlByID(ctx, a.store.db, room, id)
	if err != nil {
		return err
	}
	if record.Status != roomControlPending {
		return respondRoomControlResolution(w, record, resolution)
	}
	if record.authority != a.rooms.controlAuthority() {
		return ErrConflict
	}
	input := record.input.input()
	if resolution.Action == "cancel" {
		// A policy may have become incompatible with current drain state.
		// Cancellation only validates the active room and current authority.
		input = roomControlInput{}
	}
	runtime, err := a.rooms.prepareRoomControl(room, actor.ID, true, input)
	if err != nil {
		return err
	}
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	result, err := a.finishRoomControl(work, actor, access, record, runtime, &resolution)
	return Respond(w, result, err)
}

func respondRoomControlResolution(w http.ResponseWriter, record roomControlRecord, resolution roomControlResolution) error {
	if record.Status == roomControlApplied && resolution.Action == "apply" ||
		record.Status == roomControlCanceled && resolution.Action == "cancel" {
		return Respond(w, record.roomControlReceipt, nil)
	}
	return ErrConflict
}
