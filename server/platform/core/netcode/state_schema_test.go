package netcode

import (
	"fmt"
	"math"
	"testing"
)

func TestSchemaFieldPatchesAndLimits(t *testing.T) {
	const spec = `{"version":1,"collection":"objects","fields":[{"name":"count","type":"int64"},{"name":"optional","type":"string"}]}`
	schema, err := ParseStateSchema([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	label := "远门"
	state := struct {
		Quantity int64 `json:"count"`
		Optional *string
	}{math.MaxInt64, &label}
	binding, err := schema.Bind("north", 7, &state)
	if err != nil {
		t.Fatal(err)
	}
	first, err := binding.AppendRecords(nil)
	if err != nil || len(first) != 2 || first[0].Owner != 7 || string(first[0].Data) != "9223372036854775807" {
		t.Fatalf("typed frame %v, err %v", first, err)
	}
	state.Optional = nil
	next, err := binding.AppendRecords(nil)
	if err != nil {
		t.Fatal(err)
	}
	transfer := recordTransfer{previous: first, current: next}
	if !transfer.advance() {
		t.Fatal("missing field removal")
	}
	patch := transfer.nextPart(1)
	if len(patch.Upserts) != 0 || len(patch.Removed) != 1 || patch.Removed[0].Id != "north.optional" || patch.MoreParts {
		t.Fatalf("incorrect field removal %v", patch)
	}
	if _, err := schema.Bind("north", 0, &struct{ Count float64 }{}); err == nil {
		t.Fatal("registered a type mismatch")
	}
	if _, err := stateContracts([]*StateSchema{schema, schema}, nil); err == nil {
		t.Fatal("duplicate collection was accepted")
	}
	var contracts []*StateSchema
	for i := 0; i < 256; i++ {
		copy := *schema
		copy.collection = fmt.Sprintf("collection-%d", i)
		contracts = append(contracts, &copy)
	}
	if _, err := stateContracts(contracts, nil); err == nil {
		t.Fatal("accepted an oversized handshake catalogue")
	}
}
