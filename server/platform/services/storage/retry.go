package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

const (
	maxStorageRetries   = 8
	storageRetryTimeout = 5 * time.Second
)

// ErrStorageRetryExhausted indicates that every attempt observed a changed read
// set before writing. It also matches ErrConflict.
var ErrStorageRetryExhausted = fmt.Errorf("%w: storage retry limit reached", ErrConflict)

var errStorageReadChanged = errors.New("storage read set changed")

// PutStorageObjectsWithRetry computes updates to trusted references. The
// callback receives the existing objects from one snapshot. Missing objects
// belong to existing accounts and are omitted. Each proposed write must refer
// to a declared key. Revisions are derived from the snapshot; a revision
// explicitly supplied by the caller must match it.
//
// The callback runs outside transactions and may be called again when any
// declared key changes, including a read-only dependency. It must honor its
// context and keep external side effects out of its computation. maxRetries
// allows 0 through 8 retries after the first attempt, within a five-second
// context. A transaction error or unknown commit result is returned as-is.
func (s Repository) PutStorageObjectsWithRetry(ctx context.Context, refs []StorageObjectRef, maxRetries int,
	update func(context.Context, []StorageObject) ([]StorageWriteRequest, error)) ([]StorageObject, error) {
	if len(refs) == 0 || len(refs) > MaxBatch || maxRetries < 0 || maxRetries > maxStorageRetries || update == nil {
		return nil, ErrInvalid
	}
	targets := make([]BatchTarget, len(refs))
	for index, ref := range refs {
		targets[index] = BatchTarget{Ref: ref, InputIndex: index}
	}
	if err := SortTargets(targets); err != nil {
		return nil, err
	}
	refs = slices.Clone(refs)
	ctx, cancel := context.WithTimeout(ctx, storageRetryTimeout)
	defer cancel()

	for attempt := 0; ; attempt++ {
		objects, err := s.storageRetryAttempt(ctx, refs, targets, update)
		if err != errStorageReadChanged {
			return objects, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if attempt == maxRetries {
			return nil, ErrStorageRetryExhausted
		}
		delay := time.Duration(1<<min(attempt+1, 5))*time.Millisecond + rand.N(4*time.Millisecond)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}

func (s Repository) storageRetryAttempt(ctx context.Context, refs []StorageObjectRef, targets []BatchTarget,
	update func(context.Context, []StorageObject) ([]StorageWriteRequest, error)) ([]StorageObject, error) {
	snapshot, err := s.ReadStorageObjects(ctx, refs)
	if err != nil {
		return nil, err
	}
	revisions := make(map[StorageObjectRef]string, len(refs))
	for _, ref := range refs {
		revisions[ref] = ""
	}
	for _, object := range snapshot {
		ref := StorageObjectRef{Collection: object.Collection, Owner: object.Owner, Key: object.Key}
		revisions[ref] = object.Revision
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	proposed, err := update(ctx, snapshot)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(proposed) > len(refs) {
		return nil, ErrInvalid
	}

	type plannedWrite struct {
		request StorageWriteRequest
		index   int
	}
	writes := make(map[StorageObjectRef]plannedWrite, len(proposed))
	for i, write := range proposed {
		ref := write.ObjectRef()
		revision, declared := revisions[ref]
		_, duplicate := writes[ref]
		if !declared || duplicate || write.Revision != "" && write.Revision != revision {
			return nil, ErrInvalid
		}
		write.Revision = revision
		if err := ValidateWrite(write); err != nil {
			return nil, err
		}
		writes[ref] = plannedWrite{request: write, index: i}
	}
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) ([]StorageObject, error) {
		if err := verifyStorageReadSet(ctx, tx, targets, revisions); err != nil {
			return nil, err
		}
		result := make([]StorageObject, len(writes))
		for _, target := range targets {
			write, ok := writes[target.Ref]
			if !ok {
				continue
			}
			object, err := putObject(ctx, tx, write.request)
			if err != nil {
				return nil, err
			}
			result[write.index] = object
		}
		return result, nil
	})
}

func verifyStorageReadSet(ctx context.Context, tx *sql.Tx, targets []BatchTarget, revisions map[StorageObjectRef]string) error {
	if err := lockBatchScopes(ctx, tx, targets); err != nil {
		return err
	}
	var absentOwners []string
	for _, target := range targets {
		if revisions[target.Ref] == "" && target.Ref.Owner != SystemStorageOwner {
			absentOwners = append(absentOwners, target.Ref.Owner)
		}
	}
	slices.Sort(absentOwners)
	// A missing row cannot be locked at READ COMMITTED. Owner locks stop
	// creates of those keys while the matching revisions are validated.
	if err := lockAccounts(ctx, tx, slices.Compact(absentOwners)...); err != nil {
		return err
	}
	for _, target := range targets {
		var revision string
		ref := target.Ref
		err := tx.QueryRowContext(ctx, `SELECT revision FROM storage_objects
			WHERE collection_key = $1 AND owner_id = $2 AND object_key = $3 FOR UPDATE`,
			ref.Collection, ref.Owner, ref.Key).Scan(&revision)
		if err != nil && !postgres.IsMissing(err) {
			return err
		}
		if revision != revisions[ref] {
			return errStorageReadChanged
		}
	}
	return nil
}
