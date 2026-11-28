package netcode

import (
	"strings"
	"testing"
)

func TestRegionalBindingPublishesOnlyDirtyFields(t *testing.T) {
	state := struct {
		Open bool
		Hint *string
	}{}
	schema, err := ParseStateSchema([]byte(`{"version":1,"collection":"gates","fields":[{"name":"open","type":"bool"},{"name":"hint","type":"string"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	binding, err := schema.Bind("north", 11, &state)
	if err != nil {
		t.Fatal(err)
	}
	publish := func(space uint32, want int) []RegionChange {
		t.Helper()
		changes, err := binding.AppendRegionChanges(nil, space, -42, 80)
		if err != nil || len(changes) != want {
			t.Fatalf("expected %d changes, got %v / %v", want, changes, err)
		}
		return changes
	}
	first := publish(0, 1)[0]
	if first.Record.Owner != 11 || first.X != -42 || string(first.Record.Data) != "false" {
		t.Fatal(first)
	}
	publish(0, 0)
	state.Open = true
	text := strings.Repeat("x", MaxRecordData+1)
	state.Hint = &text
	if _, err := binding.AppendRegionChanges(nil, 0, -42, 80); err == nil {
		t.Fatal("accepted an oversized hint")
	}
	text = "open"
	publish(0, 2)
	for _, moved := range publish(2, 2) {
		if moved.Space != 2 || moved.Record.Owner != 11 {
			t.Fatal(moved)
		}
	}
	state.Hint = nil
	if c := publish(2, 1)[0]; !c.Remove || c.Record.ID != "north.hint" {
		t.Fatal(c)
	}
	if removed := binding.RemoveRegionRecords(nil); len(removed) != 1 || !removed[0].Remove || removed[0].Record.ID != "north.open" {
		t.Fatal(removed)
	}
	if removed := binding.RemoveRegionRecords(nil); len(removed) != 0 {
		t.Fatal(removed)
	}
	publish(2, 1)
}
