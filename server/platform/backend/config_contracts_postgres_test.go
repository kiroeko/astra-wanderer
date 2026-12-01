package backend

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
)

func TestPostgresGameConfigContractIsSharedAndImmutable(t *testing.T) {
	entry := testPostgresStore(t)
	ctx := t.Context()
	worker, err := OpenStore(ctx, os.Getenv("ASTRA_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { worker.Close() })
	operator := postgresConfigOperator(t, entry)
	spec := configs.Definition{Key: rand.Text(), Schema: json.RawMessage(`{
		"type":"object","properties":{"coins":{"type":"integer","minimum":1}},"required":["coins"]
	}`), DefaultValue: json.RawMessage(`{"coins":1}`)}
	unstructured := configs.Publication{Key: spec.Key, RolloutPercent: 100, Value: json.RawMessage(`{"coins":"untyped"}`)}
	if _, err := worker.configPublication.Publish(ctx, operator, "untyped", unstructured); err != nil {
		t.Fatal(err)
	}
	badDefault := spec
	badDefault.DefaultValue = json.RawMessage(`{"coins":0}`)
	if err := entry.Configs.Register(ctx, badDefault); err == nil {
		t.Fatal("registered a default rejected by the contract")
	}
	if err := entry.Configs.Register(ctx, spec); err != nil {
		t.Fatal(err)
	}
	copyOfSpec := spec
	copyOfSpec.Schema = json.RawMessage(`{"required":["coins"],"properties":{"coins":{"minimum":1,"type":"integer"}},"type":"object"}`)
	if err := worker.Configs.Register(ctx, copyOfSpec); err != nil {
		t.Fatalf("identical reordered schema should register on the second host: %v", err)
	}
	badDefault.DefaultValue = json.RawMessage(`{"coins":2}`)
	if err := worker.Configs.Register(ctx, badDefault); !errors.Is(err, configs.ErrConflict) {
		t.Fatalf("host must not substitute a different default: %v", err)
	}
	for _, host := range []*Store{entry, worker} {
		read, err := host.Configs.Read(ctx, operator.ID, spec.Key)
		if err != nil || !read.Default || string(read.Value) != `{"coins":1}` {
			t.Fatalf("invalid stored value must fall back to the same declared default: %+v %v", read, err)
		}
	}
	if _, err := worker.configPublication.Publish(ctx, operator, "rejected", unstructured); !errors.Is(err, configs.ErrInvalid) {
		t.Fatalf("publish after registration accepted the invalid legacy value: %v", err)
	}
	spec.Key, spec.DefaultValue = rand.Text(), nil
	if err := entry.Configs.Register(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Configs.Read(ctx, operator.ID, spec.Key); !errors.Is(err, configs.ErrNotFound) {
		t.Fatalf("missing release with no default: %v", err)
	}
	spec.Key = rand.Text()
	spec.Schema = json.RawMessage(`{"type":"object","properties":{"rate":{"minimum":1.0000000000000000001}}}`)
	spec.DefaultValue = json.RawMessage(`{"rate":1.0000000000000000001}`)
	if err := entry.Configs.Register(ctx, spec); err != nil {
		t.Fatal(err)
	}
	defaulted, err := worker.Configs.Read(ctx, operator.ID, spec.Key)
	if err != nil || !defaulted.Default || string(defaulted.Value) != string(spec.DefaultValue) {
		t.Fatalf("another host lost the exact default: %+v %v", defaulted, err)
	}
	precise := configs.Publication{Key: spec.Key, RolloutPercent: 100, Value: spec.DefaultValue}
	published, err := worker.configPublication.Publish(ctx, operator, "precise", precise)
	if err != nil {
		t.Fatal(err)
	}
	read, err := entry.Configs.Read(ctx, operator.ID, spec.Key)
	if err != nil || read.ID != published.ID || !strings.Contains(string(read.Value), "1.0000000000000000001") {
		t.Fatalf("JSONB lost decimal precision between hosts: %+v %v", read, err)
	}
}

func postgresConfigOperator(t *testing.T, store *Store) Identity {
	t.Helper()
	actor, err := store.CreateAccount(t.Context(), identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "Config operator", Password: rand.Text()}, Operator)
	if err != nil {
		t.Fatal(err)
	}
	return Identity{Account: actor}
}
