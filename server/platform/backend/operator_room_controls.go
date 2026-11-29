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
	roomControlPending = "pending"
	roomControlApplied = "applied"
	roomControlStale   = "stale"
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
	authority string
	hash      []byte
}

type roomControlInput struct {
	admission *RoomAdmissionUpdate
	listing   *roomdirectory.RoomListingUpdate
}

func (input roomControlInput) data() any {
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

func readRoomControl(ctx context.Context, db rowQuery, actor, key string, waitForCommit bool) (roomControlRecord, error) {
	var record roomControlRecord
	var applied []byte
	query := `SELECT operation_id, request_key, room_id, control_kind, authority, revision, payload_hash, applied_room
		FROM room_control_operations WHERE actor_id = $1 AND request_key = $2`
	if waitForCommit {
		query += " FOR SHARE"
	}
	err := db.QueryRowContext(ctx, query, actor, key).Scan(&record.ID, &record.Key, &record.RoomID, &record.Kind,
		&record.authority, &record.Revision, &record.hash, &applied)
	if err != nil {
		return record, err
	}
	record.Status = roomControlPending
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
		WHERE room_id = $1 AND authority = $2 AND applied_room IS NULL)`, room, authority).Scan(&pending)
	if err != nil {
		return err
	}
	if pending {
		return errRoomControlPending
	}
	return nil
}

func authorizeRoomControl(ctx context.Context, tx *sql.Tx, actor Identity, access [32]byte, kind string) error {
	if err := requireOperatorPermissions(ctx, tx, actor, "rooms."+kind); err != nil {
		return err
	}
	return lockAccessSession(ctx, tx, actor, access)
}

func (a *API) beginRoomControl(ctx context.Context, actor Identity, access [32]byte, room, kind, key string,
	digest [32]byte,
) (roomControlRecord, error) {
	authority := a.rooms.controlAuthority()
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
		id := rand.Text()
		_, err = tx.ExecContext(ctx, `INSERT INTO room_control_operations
			(operation_id, actor_id, request_key, room_id, control_kind, authority, revision, payload_hash)
			VALUES ($1, $2, $3, $4::varchar, $5, $6::varchar, (
				SELECT COALESCE(MAX(revision), 0) + 1 FROM room_control_operations WHERE room_id = $4::varchar AND authority = $6::varchar
			), $7)`, id, actor.ID, key, room, kind, authority, digest[:])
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
	if prior.Status != roomControlApplied {
		if forwarded, err := a.routeOperatorRoom(w, request, room); forwarded || err != nil {
			return err
		}
	}

	var input roomControlInput
	if kind == "admission" {
		input.admission = new(RoomAdmissionUpdate)
	} else {
		input.listing = new(roomdirectory.RoomListingUpdate)
	}
	if err := ReadJSON(w, request, input.data()); err != nil {
		return err
	}
	digest, err := input.digest(room, kind)
	if err != nil {
		return err
	}
	if prior.ID != "" && !bytes.Equal(prior.hash, digest[:]) {
		return ErrConflict
	}
	if prior.Status == roomControlApplied {
		replay, err := a.beginRoomControl(ctx, actor, access, room, kind, key, digest)
		if err != nil {
			return err
		}
		// An applied receipt remains queryable even after the room closed.
		// If its runtime is local, repair an unresolved listing install now.
		if kind == "listing" && replay.authority == a.rooms.controlAuthority() {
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
	record, err := a.beginRoomControl(ctx, actor, access, room, kind, key, digest)
	if err != nil {
		return err
	}
	if record.Status == roomControlApplied {
		return Respond(w, record.roomControlReceipt, nil)
	}
	// Keep the authoritative publication attempt alive if the HTTP response
	// is interrupted. The durable operation remains retryable on failure.
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	result, err := a.finishRoomControl(work, actor, access, record, runtime, input)
	return Respond(w, result, err)
}

func (a *API) finishRoomControl(ctx context.Context, actor Identity, access [32]byte, record roomControlRecord,
	runtime roomInstance, input roomControlInput,
) (roomControlReceipt, error) {
	if !a.rooms.LeaseActive() {
		return roomControlReceipt{}, roomdirectory.ErrUnavailable
	}
	if input.admission != nil {
		if err := applyRoomAdmission(ctx, runtime, *input.admission); err != nil {
			return roomControlReceipt{}, err
		}
	}
	observed, err := a.rooms.Get(record.RoomID)
	if err != nil {
		return roomControlReceipt{}, err
	}
	view, err := a.commitRoomControl(ctx, actor, access, record, runtime, observed, input)
	if err != nil {
		return roomControlReceipt{}, err
	}
	if input.listing != nil {
		a.rooms.installRoomListing(record.RoomID, runtime, view.CreateRoom)
		runtime.control.pendingListing = nil
	}
	record.Status, record.Room = roomControlApplied, &view
	return record.roomControlReceipt, nil
}

// The directory projection, audit and immutable receipt commit together.
// The caller holds the room's control gate.
func (a *API) commitRoomControl(ctx context.Context, actor Identity, access [32]byte, record roomControlRecord,
	runtime roomInstance, observed roomdirectory.RoomView, input roomControlInput,
) (roomdirectory.RoomView, error) {
	return InTx(ctx, a.store, func(tx *sql.Tx) (roomdirectory.RoomView, error) {
		if err := authorizeRoomControl(ctx, tx, actor, access, record.Kind); err != nil {
			return roomdirectory.RoomView{}, err
		}
		var outstanding string
		err := tx.QueryRowContext(ctx, `SELECT operation_id FROM room_control_operations WHERE room_id = $1 AND authority = $2
			ORDER BY revision DESC LIMIT 1 FOR UPDATE`, record.RoomID, record.authority).Scan(&outstanding)
		if err != nil {
			return roomdirectory.RoomView{}, err
		}
		if outstanding != record.ID {
			return roomdirectory.RoomView{}, ErrConflict
		}
		directory := a.rooms.directory
		if directory != nil {
			if err := directory.lockControlledRoom(ctx, tx, record.RoomID); err != nil {
				return roomdirectory.RoomView{}, err
			}
		}
		if err := writeCompletedAudit(ctx, tx, actor.ID, "room_"+record.Kind, record.RoomID, struct {
			Operation string `json:"operation_id"`
			Key       string `json:"request_key"`
			Input     any    `json:"input"`
		}{record.ID, record.Key, input.data()}); err != nil {
			return roomdirectory.RoomView{}, err
		}
		view, err := a.rooms.publishRoomControlTx(ctx, tx, observed, input, record.ID)
		if err != nil {
			return roomdirectory.RoomView{}, err
		}
		// Check the live authority again after any blocked projection/audit.
		if directory != nil {
			if err := directory.lockControlledRoom(ctx, tx, record.RoomID); err != nil {
				return roomdirectory.RoomView{}, err
			}
		}
		body, err := json.Marshal(view)
		if err != nil {
			return roomdirectory.RoomView{}, err
		}
		result, err := tx.ExecContext(ctx, `UPDATE room_control_operations SET applied_room = $3
			WHERE actor_id = $1 AND request_key = $2 AND applied_room IS NULL`, actor.ID, record.Key, body)
		if err != nil {
			return roomdirectory.RoomView{}, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return roomdirectory.RoomView{}, err
		}
		if count != 1 {
			return roomdirectory.RoomView{}, ErrConflict
		}
		if input.listing != nil {
			runtime.control.pendingListing = &roomListingInstallation{actor: actor.ID, key: record.Key}
		}
		return view, nil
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
		if err := requireOperatorPermissions(ctx, tx, actor, "rooms.read", "rooms."+record.Kind); err != nil {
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
