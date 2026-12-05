// Package worlds owns the storage contract for durable world documents.
// Its callers select and authorize the world before committing their transaction.
package worlds

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

const formatVersion = 1

var (
	ErrInvalid              = errors.New("invalid world document")
	ErrConflict             = errors.New("world revision cannot be advanced")
	ErrProjectionSuperseded = errors.New("a newer world revision is available for projection")
	ErrCorrupt              = errors.New("invalid stored world document")
)

// StateError maps world lookup and revision errors to the request contract.
func StateError(err error) error {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return postgres.ErrNotFound
	case errors.Is(err, ErrInvalid):
		return postgres.ErrInvalid
	case errors.Is(err, ErrConflict):
		return postgres.ErrConflict
	default:
		return err
	}
}

type PersonalPosition = netcode.SpatialPosition

type Snapshot struct {
	ID       string
	Revision uint64
	Data     json.RawMessage
}

func (saved Snapshot) NextRevision() (uint64, error) {
	return nextRevision(saved.Revision)
}

func nextRevision(current uint64) (uint64, error) {
	if current == 0 || current == math.MaxUint64 {
		return 0, ErrConflict
	}
	return current + 1, nil
}

type Change struct {
	ID       string
	Revision uint64
	Data     json.RawMessage
}

type StateReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const columns = "id, revision, format_version, state_data"
const selectID = `SELECT ` + columns + ` FROM world_states WHERE id = $1 AND retired_at IS NULL`
const selectOwner = `SELECT ` + columns + ` FROM world_states WHERE owner_id = $1 AND mode_key = $2 AND personal = $3 AND retired_at IS NULL`

func validData(data []byte) bool {
	return len(data) <= netcode.MaxWorldStateBytes && bytes.HasPrefix(bytes.TrimSpace(data), []byte{'{'}) &&
		utf8.Valid(data) && json.Valid(data)
}

func scan(row *sql.Row) (Snapshot, error) {
	var saved Snapshot
	var format uint32
	var data []byte
	if err := row.Scan(&saved.ID, &saved.Revision, &format, &data); err != nil {
		return Snapshot{}, err
	}
	// PostgreSQL has already decoded these JSONB bytes. Check the v1 envelope
	// and the size of the canonical form read by a recovering host.
	if format != formatVersion || saved.Revision == 0 || len(data) > netcode.MaxWorldStateBytes || !bytes.HasPrefix(data, []byte{'{'}) {
		return Snapshot{}, fmt.Errorf("world %s: %w", saved.ID, ErrCorrupt)
	}
	saved.Data = data
	return saved, nil
}

func Read(ctx context.Context, db StateReader, id string) (Snapshot, error) {
	return scan(db.QueryRowContext(ctx, selectID, id))
}

func ReadPersonal(ctx context.Context, db StateReader, id string) (Snapshot, error) {
	return scan(db.QueryRowContext(ctx, selectID+` AND personal`, id))
}

func ReadOwned(ctx context.Context, db StateReader, owner, mode string, personal bool) (Snapshot, error) {
	return scan(db.QueryRowContext(ctx, selectOwner, owner, mode, personal))
}

func ReadSharedTx(ctx context.Context, tx *sql.Tx, id string) (Snapshot, error) {
	return scan(tx.QueryRowContext(ctx, selectID+` FOR SHARE`, id))
}

func LockTx(ctx context.Context, tx *sql.Tx, id string) (Snapshot, error) {
	return scan(tx.QueryRowContext(ctx, selectID+` FOR UPDATE`, id))
}

func LockPersonalTx(ctx context.Context, tx *sql.Tx, id string) (Snapshot, error) {
	return scan(tx.QueryRowContext(ctx, selectID+` AND personal FOR UPDATE`, id))
}

func LockOwnedTx(ctx context.Context, tx *sql.Tx, owner, mode string, personal bool) (Snapshot, error) {
	return scan(tx.QueryRowContext(ctx, selectOwner+` FOR UPDATE`, owner, mode, personal))
}

func LockOwnedTemporaryTx(ctx context.Context, tx *sql.Tx, owner, mode string) (Snapshot, error) {
	return scan(tx.QueryRowContext(ctx, selectOwner+` AND temporary FOR UPDATE`, owner, mode, true))
}

// OpenTx returns the existing world or initializes it once for this owner and mode.
func OpenTx(ctx context.Context, tx *sql.Tx, owner, mode string, personal bool, initial []byte) (Snapshot, error) {
	saved, err := scan(tx.QueryRowContext(ctx, selectOwner+` AND NOT temporary`, owner, mode, personal))
	if !errors.Is(err, sql.ErrNoRows) {
		return saved, err
	}
	saved, err = CreateTx(ctx, tx, owner, mode, personal, initial)
	if !errors.Is(err, sql.ErrNoRows) {
		return saved, err
	}
	return scan(tx.QueryRowContext(ctx, selectOwner+` AND NOT temporary`, owner, mode, personal))
}

// CreateTx initializes a v1 world and returns sql.ErrNoRows if another world
// occupied the owner/mode slot or the owner was already retired.
func CreateTx(ctx context.Context, tx *sql.Tx, owner, mode string, personal bool, initial []byte) (Snapshot, error) {
	return createTx(ctx, tx, owner, mode, personal, false, initial)
}

func CreateTemporaryTx(ctx context.Context, tx *sql.Tx, owner, mode string, initial []byte) (Snapshot, error) {
	return createTx(ctx, tx, owner, mode, true, true, initial)
}

func createTx(ctx context.Context, tx *sql.Tx, owner, mode string, personal, temporary bool, initial []byte) (Snapshot, error) {
	if !validData(initial) {
		return Snapshot{}, ErrInvalid
	}
	var data []byte
	saved := Snapshot{ID: rand.Text()}
	err := tx.QueryRowContext(ctx, `INSERT INTO world_states (id, owner_id, mode_key, format_version, state_data, personal, temporary)
		SELECT $1, id, $3, $4, $5::jsonb, $6, $7 FROM accounts WHERE id = $2 AND deletion_requested_at IS NULL
		ON CONFLICT (owner_id, mode_key) WHERE retired_at IS NULL DO NOTHING RETURNING revision, state_data`,
		saved.ID, owner, mode, formatVersion, string(initial), personal, temporary).Scan(&saved.Revision, &data)
	if err != nil {
		return Snapshot{}, err
	}
	if len(data) > netcode.MaxWorldStateBytes {
		return Snapshot{}, ErrInvalid
	}
	saved.Data = data
	return saved, nil
}

// SaveTx advances one previously read revision inside the caller's transaction.
// A caller receiving any error must roll back its world and domain writes.
func SaveTx(ctx context.Context, tx *sql.Tx, prior Snapshot, data json.RawMessage) (Snapshot, error) {
	revision, err := prior.NextRevision()
	if err != nil {
		return Snapshot{}, err
	}
	if err := SaveBatchTx(ctx, tx, []Change{{ID: prior.ID, Revision: prior.Revision, Data: data}}); err != nil {
		return Snapshot{}, err
	}
	return Snapshot{ID: prior.ID, Revision: revision, Data: data}, nil
}

// SaveBatchTx advances locked worlds with the same validation and CAS rule as
// a single save. A mismatch invalidates the caller's entire transaction.
func SaveBatchTx(ctx context.Context, tx *sql.Tx, changes []Change) error {
	if len(changes) == 0 {
		return nil
	}
	ids := make([]string, len(changes))
	revisions := make([]string, len(changes))
	documents := make([]string, len(changes))
	for i, change := range changes {
		if !validData(change.Data) {
			return ErrInvalid
		}
		if _, err := nextRevision(change.Revision); err != nil {
			return err
		}
		ids[i], revisions[i], documents[i] = change.ID, strconv.FormatUint(change.Revision, 10), string(change.Data)
	}
	rows, err := tx.QueryContext(ctx, `UPDATE world_states w SET state_data = pending.document::jsonb, revision = w.revision + 1
		FROM unnest($1::varchar[], $2::text[], $3::text[]) AS pending(id, revision, document)
		WHERE w.id = pending.id AND w.retired_at IS NULL AND w.format_version = $4 AND w.revision = pending.revision::numeric
		RETURNING octet_length(w.state_data::text)`, ids, revisions, documents, formatVersion)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var size int
		if err := rows.Scan(&size); err != nil {
			return err
		}
		if size > netcode.MaxWorldStateBytes {
			return ErrInvalid
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != len(changes) {
		return ErrConflict
	}
	return nil
}

func DeleteOwnedTx(ctx context.Context, tx *sql.Tx, owner string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM world_states WHERE owner_id = $1`, owner)
	return err
}
