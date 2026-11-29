package netcode

import (
	"bytes"
	"testing"
)

func TestStateGraphValuesTrackIndividualAttributes(t *testing.T) {
	schema, err := ParseStateGraph([]byte(`{"version":1,"collection":"attributes","root":"actor",
		"types":{"actor":[{"name":"stats","type":"values"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	actor := struct {
		ID    string
		Stats map[string]StateGraphValue
	}{ID: "a1", Stats: map[string]StateGraphValue{
		"cast": StateGraphBool(false), "hp": StateGraphInt64(0), "scale": StateGraphDecimal(-1250), "title": StateGraphString(""),
	}}
	bound, err := schema.Bind(13, &actor)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := bound.AppendRegionChanges(nil, 0, 10, 20)
	if err != nil || len(changes) != 5 || !bytes.Equal(changes[1].Record.Data, []byte(`["bool",false]`)) ||
		!bytes.Equal(changes[2].Record.Data, []byte(`["int64",0]`)) ||
		!bytes.Equal(changes[3].Record.Data, []byte(`["decimal",-1250]`)) ||
		!bytes.Equal(changes[4].Record.Data, []byte(`["string",""]`)) {
		t.Fatalf("wrong typed baseline: %+v, %v", changes, err)
	}
	actor.Stats["cast"] = StateGraphBool(true)
	delete(actor.Stats, "scale")
	changes, err = bound.AppendRegionChanges(nil, 0, 10, 20)
	if err != nil || len(changes) != 2 || changes[0].Record.ID != "a1.a1.stats.cast" ||
		changes[0].Record.Owner != 13 || !bytes.Equal(changes[0].Record.Data, []byte(`["bool",true]`)) ||
		changes[1].Record.ID != "a1.a1.stats.scale" || !changes[1].Remove {
		t.Fatalf("wrong typed delta: %+v, %v", changes, err)
	}
	actor.Stats["title"] = StateGraphValue{}
	if changes, err := bound.AppendRegionChanges(nil, 0, 10, 20); err == nil || len(changes) != 0 {
		t.Fatalf("uninitialized value published: %+v, %v", changes, err)
	}
	actor.Stats["title"] = StateGraphString("")
	if changes, err := bound.AppendRegionChanges(nil, 0, 10, 20); err != nil || len(changes) != 0 {
		t.Fatalf("failed update changed the published baseline: %+v, %v", changes, err)
	}
}
