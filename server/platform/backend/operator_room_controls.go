package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const (
	roomControlPending  = "pending"
	roomControlApplied  = "applied"
	roomControlCanceled = "cancelled"
	roomControlStale    = "stale"
	roomControlPolicy   = "policy"
)

var errRoomControlPending = &HTTPError{Status: http.StatusConflict, Code: "room_control_pending",
	Message: "an earlier room control operation is pending"}

type roomControlReceipt struct {
	ID       string                  `json:"operation_id"`
	Key      string                  `json:"request_key"`
	RoomID   string                  `json:"room_id"`
	Kind     string                  `json:"kind"`
	Status   string                  `json:"status"`
	Revision int64                   `json:"revision,string"`
	Room     *roomdirectory.RoomView `json:"room,omitempty"`
}

type roomControlRecord struct {
	roomControlReceipt
	actor     string
	authority string
	hash      []byte
	input     roomPolicyUpdate
	previous  roomControlPolicyView
}

type roomControlInput struct {
	admission *RoomAdmissionUpdate
	listing   *roomdirectory.RoomListingUpdate
}

type roomPolicyUpdate struct {
	Admission *RoomAdmissionUpdate             `json:"admission"`
	Listing   *roomdirectory.RoomListingUpdate `json:"listing"`
}

func (input roomControlInput) policy() roomPolicyUpdate {
	return roomPolicyUpdate{Admission: input.admission, Listing: input.listing}
}

func (update roomPolicyUpdate) input() roomControlInput {
	return roomControlInput{admission: update.Admission, listing: update.Listing}
}

type roomControlPolicyView struct {
	Capacity           int               `json:"capacity"`
	Accepting          bool              `json:"accepting"`
	ReservationSeconds int               `json:"reservation_seconds"`
	Labels             map[string]string `json:"labels"`
	Unlisted           bool              `json:"unlisted"`
}

func roomControlPolicyOf(view roomdirectory.RoomView) roomControlPolicyView {
	return roomControlPolicyView{view.Capacity, view.Accepting, view.ReservationSeconds, view.Labels, view.Unlisted}
}

func (input roomControlInput) data() any {
	if input.admission != nil && input.listing != nil {
		return roomPolicyUpdate{Admission: input.admission, Listing: input.listing}
	}
	if input.admission != nil {
		return input.admission
	}
	return input.listing
}

func (input roomControlInput) digest(room, kind string) ([32]byte, error) {
	body, err := json.Marshal(struct {
		Room, Kind string
		Input      any
	}{room, kind, input.data()})
	return sha256.Sum256(body), err
}

const roomControlColumns = `operation_id, request_key, room_id, control_kind, authority, revision,
	actor_id, payload_hash, payload, previous_policy, applied_room, cancelled`

func readRoomControl(ctx context.Context, db rowQuery, actor, key string, waitForCommit bool) (roomControlRecord, error) {
	query := `SELECT ` + roomControlColumns + ` FROM room_control_operations WHERE actor_id = $1 AND request_key = $2`
	if waitForCommit {
		query += " FOR SHARE"
	}
	return scanRoomControl(db.QueryRowContext(ctx, query, actor, key))
}

func scanRoomControl(row interface{ Scan(...any) error }) (roomControlRecord, error) {
	var record roomControlRecord
	var payload, previous, applied []byte
	var cancelled bool
	err := row.Scan(&record.ID, &record.Key, &record.RoomID, &record.Kind, &record.authority, &record.Revision,
		&record.actor, &record.hash, &payload, &previous, &applied, &cancelled)
	if err != nil {
		return record, err
	}
	if err := json.Unmarshal(payload, &record.input); err != nil {
		return record, err
	}
	if err := json.Unmarshal(previous, &record.previous); err != nil {
		return record, err
	}
	record.Status = roomControlPending
	if cancelled {
		record.Status = roomControlCanceled
	}
	if applied != nil {
		if err := json.Unmarshal(applied, &record.Room); err != nil {
			return record, err
		}
		record.Status = roomControlApplied
	}
	return record, nil
}

func (r *Rooms) controlAuthority() string {
	if r.directory == nil {
		return ""
	}
	return r.directory.incarnation
}

func (r *Rooms) controlStore() *Store {
	if r.directory != nil {
		return r.directory.store
	}
	return r.store
}

func requireNoPendingRoomControl(ctx context.Context, db rowQuery, room, authority string) error {
	var pending bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM room_control_operations
		WHERE room_id = $1 AND authority = $2 AND applied_room IS NULL AND NOT cancelled)`, room, authority).Scan(&pending)
	if err != nil {
		return err
	}
	if pending {
		return errRoomControlPending
	}
	return nil
}

func roomControlPermissions(kind string) []string {
	if kind == roomControlPolicy {
		return []string{"rooms.admission", "rooms.listing"}
	}
	return []string{"rooms." + kind}
}

func authorizeRoomControl(ctx context.Context, tx *sql.Tx, actor Identity, access [32]byte, kind string) error {
	if err := requireOperatorPermissions(ctx, tx, actor, roomControlPermissions(kind)...); err != nil {
		return err
	}
	return lockAccessSession(ctx, tx, actor, access)
}

func (a *API) beginRoomControl(ctx context.Context, actor Identity, access [32]byte, room, kind, key string,
	digest [32]byte, input roomControlInput,
) (roomControlRecord, error) {
	authority := a.rooms.controlAuthority()
	before, roomErr := a.rooms.Get(room)
	return InTx(ctx, a.store, func(tx *sql.Tx) (roomControlRecord, error) {
		if err := authorizeRoomControl(ctx, tx, actor, access, kind); err != nil {
			return roomControlRecord{}, err
		}
		// Bind a key across all rooms, including the ambiguous commit case.
		// The room guard orders distinct keys within the local authority.
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
			"room-control:"+actor.ID+":"+key); err != nil {
			return roomControlRecord{}, err
		}
		current, err := readRoomControl(ctx, tx, actor.ID, key, false)
		if err == nil {
			if current.RoomID != room || current.Kind != kind || !bytes.Equal(current.hash, digest[:]) ||
				current.Status == roomControlPending && current.authority != authority {
				return roomControlRecord{}, ErrConflict
			}
			if current.Status == roomControlPending && a.rooms.directory != nil {
				if err := a.rooms.directory.lockControlledRoom(ctx, tx, room); err != nil {
					return roomControlRecord{}, err
				}
			}
			return current, nil
		}
		if !IsMissing(err) {
			return roomControlRecord{}, err
		}
		if directory := a.rooms.directory; directory != nil {
			if err := directory.lockControlledRoom(ctx, tx, room); err != nil {
				return roomControlRecord{}, err
			}
		}
		if err := requireNoPendingRoomControl(ctx, tx, room, authority); err != nil {
			return roomControlRecord{}, err
		}
		if roomErr != nil {
			return roomControlRecord{}, roomErr
		}
		payload, err := json.Marshal(input.policy())
		if err != nil {
			return roomControlRecord{}, err
		}
		previous, err := json.Marshal(roomControlPolicyOf(before))
		if err != nil {
			return roomControlRecord{}, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO room_control_operations
			(operation_id, actor_id, request_key, room_id, control_kind, authority, revision, payload_hash, payload, previous_policy)
			VALUES ($1, $2, $3, $4::varchar, $5, $6::varchar, (
				SELECT COALESCE(MAX(revision), 0) + 1 FROM room_control_operations WHERE room_id = $4::varchar AND authority = $6::varchar
			), $7, $8, $9)`, rand.Text(), actor.ID, key, room, kind, authority, digest[:], payload, previous)
		if err != nil {
			return roomControlRecord{}, DuplicateRecord(err)
		}
		return readRoomControl(ctx, tx, actor.ID, key, false)
	})
}

func (a *API) handleRoomControl(w http.ResponseWriter, request *http.Request, actor Identity, kind string) error {
	ctx := request.Context()
	room, key := request.PathValue("room"), request.Header.Get("Idempotency-Key")
	if !ValidKey(room, 64) || !ValidKey(key, 96) || request.URL.RawQuery != "" {
		return ErrInvalid
	}
	_, token, _ := strings.Cut(request.Header.Get("Authorization"), " ")
	access, valid := tokenHash(token)
	if !valid {
		return ErrUnauthorized
	}
	prior, err := readRoomControl(ctx, a.store.db, actor.ID, key, false)
	if err != nil && !IsMissing(err) {
		return err
	}
	if err == nil && (prior.RoomID != room || prior.Kind != kind) {
		return ErrConflict
	}
	if prior.Status != roomControlApplied && prior.Status != roomControlCanceled {
		if forwarded, err := a.routeOperatorRoom(w, request, room); forwarded || err != nil {
			return err
		}
	}

	input, err := readRoomControlInput(w, request, kind)
	if err != nil {
		return err
	}
	digest, err := input.digest(room, kind)
	if err != nil {
		return err
	}
	if prior.ID != "" && !bytes.Equal(prior.hash, digest[:]) {
		return ErrConflict
	}
	if prior.Status == roomControlApplied || prior.Status == roomControlCanceled {
		replay, err := a.beginRoomControl(ctx, actor, access, room, kind, key, digest, input)
		if err != nil {
			return err
		}
		// An applied receipt remains queryable even after the room closed.
		// If its runtime is local, repair an unresolved install now.
		if replay.authority == a.rooms.controlAuthority() {
			if release, err := a.rooms.lockRoomControl(ctx, room); err == nil {
				release()
			}
		}
		return Respond(w, replay.roomControlReceipt, nil)
	}

	release, err := a.rooms.lockRoomControl(ctx, room)
	if err != nil {
		return err
	}
	defer release()
	runtime, err := a.rooms.prepareRoomControl(room, actor.ID, true, input)
	if err != nil {
		return err
	}
	record, err := a.beginRoomControl(ctx, actor, access, room, kind, key, digest, input)
	if err != nil {
		return err
	}
	if record.Status != roomControlPending {
		return Respond(w, record.roomControlReceipt, nil)
	}
	// Keep the authoritative publication attempt alive if the HTTP response
	// is interrupted. The durable operation remains retryable on failure.
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	result, err := a.finishRoomControl(work, actor, access, record, runtime, nil)
	return Respond(w, result, err)
}

func readRoomControlInput(w http.ResponseWriter, request *http.Request, kind string) (roomControlInput, error) {
	var input roomControlInput
	switch kind {
	case roomControlPolicy:
		var update roomPolicyUpdate
		if err := ReadJSON(w, request, &update); err != nil {
			return input, err
		}
		if update.Admission == nil || update.Listing == nil {
			return input, ErrInvalid
		}
		return roomControlInput{admission: update.Admission, listing: update.Listing}, nil
	case "admission":
		input.admission = new(RoomAdmissionUpdate)
	case "listing":
		input.listing = new(roomdirectory.RoomListingUpdate)
	}
	return input, ReadJSON(w, request, input.data())
}

func (a *API) finishRoomControl(ctx context.Context, actor Identity, access [32]byte, record roomControlRecord,
	runtime roomInstance, resolution *roomControlResolution,
) (roomControlReceipt, error) {
	if !a.rooms.LeaseActive() {
		return roomControlReceipt{}, roomdirectory.ErrUnavailable
	}
	observed, err := a.rooms.Get(record.RoomID)
	if err != nil {
		return roomControlReceipt{}, err
	}
	receipt, err := a.commitRoomControl(ctx, actor, access, record, runtime, observed, resolution)
	if err != nil {
		return roomControlReceipt{}, err
	}
	if receipt.Room != nil {
		if err := a.rooms.installRoomControl(ctx, record.RoomID, runtime, *receipt.Room, record.input.Admission); err != nil {
			return roomControlReceipt{}, err
		}
	}
	return receipt, nil
}

// The directory projection, audit and immutable receipt commit together.
// The caller holds the room's control gate.
func (a *API) commitRoomControl(ctx context.Context, actor Identity, access [32]byte, record roomControlRecord,
	runtime roomInstance, observed roomdirectory.RoomView, resolution *roomControlResolution,
) (roomControlReceipt, error) {
	input := record.input.input()
	return InTx(ctx, a.store, func(tx *sql.Tx) (roomControlReceipt, error) {
		if err := authorizeRoomControl(ctx, tx, actor, access, record.Kind); err != nil {
			return roomControlReceipt{}, err
		}
		if resolution != nil {
			if err := requireOperatorPermissions(ctx, tx, actor, "rooms.read", "rooms.resolve"); err != nil {
				return roomControlReceipt{}, err
			}
		}
		var outstanding string
		err := tx.QueryRowContext(ctx, `SELECT operation_id FROM room_control_operations WHERE room_id = $1 AND authority = $2
			ORDER BY revision DESC LIMIT 1 FOR UPDATE`, record.RoomID, record.authority).Scan(&outstanding)
		if err != nil {
			return roomControlReceipt{}, err
		}
		if outstanding != record.ID {
			return roomControlReceipt{}, ErrConflict
		}
		directory := a.rooms.directory
		if directory != nil {
			if err := directory.lockControlledRoom(ctx, tx, record.RoomID); err != nil {
				return roomControlReceipt{}, err
			}
		}
		action := "room_" + record.Kind
		cancel := resolution != nil && resolution.Action == "cancel"
		if cancel {
			action = "room_control_cancel"
		}
		if err := writeCompletedAudit(ctx, tx, actor.ID, action, record.RoomID, struct {
			Operation   string                 `json:"operation_id"`
			Key         string                 `json:"request_key"`
			RequestedBy string                 `json:"requested_by"`
			Input       any                    `json:"input"`
			Resolution  *roomControlResolution `json:"resolution,omitempty"`
		}{record.ID, record.Key, record.actor, input.data(), resolution}); err != nil {
			return roomControlReceipt{}, err
		}
		var body []byte
		record.Status = roomControlCanceled
		if !cancel {
			view, err := a.rooms.publishRoomControlTx(ctx, tx, observed, input)
			if err != nil {
				return roomControlReceipt{}, err
			}
			body, err = json.Marshal(view)
			if err != nil {
				return roomControlReceipt{}, err
			}
			record.Status, record.Room = roomControlApplied, &view
		}
		// Check the live authority again after any blocked projection/audit.
		if directory != nil {
			if err := directory.lockControlledRoom(ctx, tx, record.RoomID); err != nil {
				return roomControlReceipt{}, err
			}
		}
		result, err := tx.ExecContext(ctx, `UPDATE room_control_operations SET applied_room = $2, cancelled = $3
			WHERE operation_id = $1 AND applied_room IS NULL AND NOT cancelled`, record.ID, body, cancel)
		if err != nil {
			return roomControlReceipt{}, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return roomControlReceipt{}, err
		}
		if count != 1 {
			return roomControlReceipt{}, ErrConflict
		}
		if !cancel {
			runtime.control.pending.Store(&roomControlInstallation{
				actor: record.actor, key: record.Key, admission: input.admission, previous: roomdirectory.RoomOccupancy(observed),
			})
		}
		return record.roomControlReceipt, nil
	})
}

func (a *API) operatorRoomControlStatus(w http.ResponseWriter, request *http.Request, actor Identity) error {
	room, key := request.PathValue("room"), request.PathValue("key")
	if !ValidKey(room, 64) || !ValidKey(key, 96) || request.URL.RawQuery != "" {
		return ErrInvalid
	}
	ctx := request.Context()
	control, err := InTx(ctx, a.store, func(tx *sql.Tx) (roomControlRecord, error) {
		record, err := readRoomControl(ctx, tx, actor.ID, key, false)
		if IsMissing(err) || err == nil && record.RoomID != room {
			return roomControlRecord{}, ErrNotFound
		}
		if err != nil {
			return roomControlRecord{}, err
		}
		required := append([]string{"rooms.read"}, roomControlPermissions(record.Kind)...)
		if err := requireOperatorPermissions(ctx, tx, actor, required...); err != nil {
			return roomControlRecord{}, err
		}
		if record.Status == roomControlPending && record.authority != "" {
			var live bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+roomdirectory.LiveRoom+
				` AND r.id = $1 AND h.incarnation = $2)`, record.RoomID, record.authority).Scan(&live)
			if err != nil {
				return roomControlRecord{}, err
			}
			if !live {
				record.Status = roomControlStale
			}
		}
		if record.Status == roomControlPending && record.authority == "" {
			if _, err := a.rooms.Get(record.RoomID); errors.Is(err, ErrNotFound) {
				record.Status = roomControlStale
			}
		}
		return record, nil
	})
	return Respond(w, control.roomControlReceipt, err)
}
