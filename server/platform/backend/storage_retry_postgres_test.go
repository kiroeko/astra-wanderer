package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresStorageRetryChecksReadOnlyDependencies(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	for _, initiallyPresent := range []bool{true, false} {
		t.Run(fmt.Sprintf("present=%t", initiallyPresent), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			collection := StorageCollection{Key: "retry-" + rand.Text()}
			owner, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Retry Test", Password: rand.Text()}, Player)
			if err != nil {
				t.Fatal(err)
			}
			refs := []StorageObjectRef{{Collection: collection.Key, Owner: owner.ID, Key: "summary"},
				{Collection: collection.Key, Owner: owner.ID, Key: "dependency"}}
			oldRevision := ""
			if initiallyPresent {
				object, err := store.PutStorageObject(ctx, collection, owner.ID, "dependency", "", json.RawMessage(`{"n":1}`))
				if err != nil {
					t.Fatal(err)
				}
				oldRevision = object.Revision
			}
			ready := make(chan struct{})
			changed := make(chan struct{})
			type outcome struct {
				objects  []StorageObject
				attempts int
				err      error
			}
			finished := make(chan outcome, 1)
			go func() {
				attempts := 0
				objects, err := store.PutStorageObjectsWithRetry(ctx, refs, 2,
					func(ctx context.Context, snapshot []StorageObject) ([]StorageWriteRequest, error) {
						attempts++
						number := 0
						for _, object := range snapshot {
							if object.Key == "dependency" {
								var value struct {
									N int `json:"n"`
								}
								if err := json.Unmarshal(object.Value, &value); err != nil {
									return nil, err
								}
								number = value.N
							}
						}
						if attempts == 1 {
							close(ready)
							select {
							case <-changed:
							case <-ctx.Done():
								return nil, ctx.Err()
							}
						}
						return []StorageWriteRequest{{Collection: collection, Owner: owner.ID, Key: "summary",
							Value: json.RawMessage(fmt.Sprintf(`{"n":%d}`, number))}}, nil
					})
				finished <- outcome{objects: objects, attempts: attempts, err: err}
			}()
			select {
			case <-ready:
			case result := <-finished:
				t.Fatalf("callback not reached: %+v", result)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if _, err := peer.PutStorageObject(ctx, collection, owner.ID, "dependency", oldRevision, json.RawMessage(`{"n":2}`)); err != nil {
				t.Fatalf("competing writer could not finish during the callback: %v", err)
			}
			close(changed)
			result := <-finished
			if result.err != nil || result.attempts != 2 || len(result.objects) != 1 {
				t.Fatalf("wanted one successful recalculation: %+v", result)
			}
			var summary struct {
				N int `json:"n"`
			}
			if err := json.Unmarshal(result.objects[0].Value, &summary); err != nil || summary.N != 2 {
				t.Fatalf("stale dependency reached committed summary: %s", result.objects[0].Value)
			}
		})
	}
}

func TestPostgresStorageRetryStopsOnBusinessErrorAndExhaustion(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	base := StorageCollection{Key: "retry-" + rand.Text()}
	owner, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Retry Test", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	ref := StorageObjectRef{Collection: base.Key, Owner: owner.ID, Key: "counter"}
	refs := []StorageObjectRef{ref}
	_, err = store.PutStorageObject(ctx, base, owner.ID, ref.Key, "", json.RawMessage(`{"n":0}`))
	if err != nil {
		t.Fatal(err)
	}
	write := func(collection StorageCollection, key string, n int) []StorageWriteRequest {
		return []StorageWriteRequest{{Collection: collection, Owner: owner.ID, Key: key,
			Value: json.RawMessage(fmt.Sprintf(`{"n":%d}`, n))}}
	}
	validatorConflict := base
	validatorConflict.Validate = func(json.RawMessage) error { return ErrConflict }
	for _, test := range []struct {
		name   string
		result []StorageWriteRequest
		err    error
		want   error
	}{
		{name: "callback conflict", err: ErrConflict, want: ErrConflict},
		{name: "validation conflict", result: write(validatorConflict, ref.Key, 10), want: ErrConflict},
		{name: "undeclared write", result: write(base, "other", 10), want: ErrInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			attempts := 0
			_, err := store.PutStorageObjectsWithRetry(t.Context(), refs, 3,
				func(context.Context, []StorageObject) ([]StorageWriteRequest, error) {
					attempts++
					return test.result, test.err
				})
			if attempts != 1 || !errors.Is(err, test.want) || errors.Is(err, ErrStorageRetryExhausted) {
				t.Fatalf("business error caused a retry or changed: %d attempts, %v", attempts, err)
			}
		})
	}
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	_, err = store.PutStorageObjectsWithRetry(canceled, refs, 3,
		func(context.Context, []StorageObject) ([]StorageWriteRequest, error) {
			cancel()
			return write(base, ref.Key, 10), nil
		})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled write returned %v", err)
	}

	attempts := 0
	_, err = store.PutStorageObjectsWithRetry(ctx, refs, 1,
		func(ctx context.Context, snapshot []StorageObject) ([]StorageWriteRequest, error) {
			attempts++
			// Simulate a different writer winning every optimistic attempt.
			_, err := peer.PutStorageObject(ctx, base, owner.ID, ref.Key, snapshot[0].Revision,
				json.RawMessage(fmt.Sprintf(`{"n":%d}`, attempts)))
			return write(base, ref.Key, 100), err
		})
	if attempts != 2 || !errors.Is(err, ErrStorageRetryExhausted) || !errors.Is(err, ErrConflict) {
		t.Fatalf("retry exhaustion: attempts %d, error %v", attempts, err)
	}
	matching, err := store.ReadStorageObjects(ctx, refs)
	if err != nil || len(matching) != 1 {
		t.Fatalf("read committed result: %+v, %v", matching, err)
	}
	var final struct {
		N int `json:"n"`
	}
	if err := json.Unmarshal(matching[0].Value, &final); err != nil || final.N != 2 {
		t.Fatalf("exhausted attempt replaced competing commit: %s", matching[0].Value)
	}
}
