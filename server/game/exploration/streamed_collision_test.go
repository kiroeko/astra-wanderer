package exploration

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestDenseAuthoredCollisionStreamsWithoutInflatingAdmission(t *testing.T) {
	layout := catalogLayout()
	for i := range 1_500 {
		x, z := int32(i%50)*3+4, int32(i/50)*3+5
		layout.Blockers = append(layout.Blockers, catalogRect(x, z, x+1, z+1))
	}
	var err error
	layout.collision, err = layout.compileCollision()
	if err != nil {
		t.Fatal(err)
	}
	view, err := layout.View()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(view)
	if err != nil || len(data) > 1024 || strings.Contains(string(data), "blockers") || len(view.Revision) != 64 {
		t.Fatalf("invalid bounded map descriptor %q: %v", data, err)
	}
	shapes, err := json.Marshal(layout.Blockers)
	if err != nil || len(shapes) <= 64<<10 {
		t.Fatalf("expected the authored geometry to exceed the room grant budget: %d, %v", len(shapes), err)
	}
	var received []Rect
	for offset := 0; ; {
		page, ok := layout.GroundCollision(view.Revision, 0, 0, offset)
		if !ok || page.Map != layout.Key || page.Revision != view.Revision || page.Offset != offset ||
			len(page.Blockers) > GroundCollisionPageSize {
			t.Fatalf("invalid page at offset %d: %v", offset, ok)
		}
		encoded, err := json.Marshal(page)
		if err != nil || len(encoded) > 64<<10 {
			t.Fatalf("collision page exceeded its budget: %d bytes, %v", len(encoded), err)
		}
		for _, blocker := range page.Blockers {
			if blocker.ID != uint32(len(received)+1) {
				t.Fatalf("inconsistent collision order: %d", blocker.ID)
			}
			received = append(received, blocker.Bounds)
		}
		if page.NextOffset == 0 {
			break
		}
		offset = page.NextOffset
	}
	if !slices.Equal(received, layout.Blockers) {
		t.Fatalf("reassembled %d of %d blockers", len(received), len(layout.Blockers))
	}
	if empty, ok := layout.GroundCollision(view.Revision, -1, -1, 0); !ok || empty.Blockers == nil || len(empty.Blockers) != 0 {
		t.Fatalf("empty valid cell was not an empty page: %+v", empty)
	}
	if _, ok := layout.GroundCollision(view.Revision, 100, 0, 0); ok {
		t.Fatal("out-of-map cell received a page")
	}
	if _, ok := layout.GroundCollision(view.Revision, 0, 0, GroundCollisionPageSize*3); ok {
		t.Fatal("out-of-range page offset was accepted")
	}
	layout.Blockers[0] = catalogRect(100, 101, 102, 103)
	layout.collision, err = layout.compileCollision()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := layout.GroundCollision(view.Revision, 0, 0, 0); ok {
		t.Fatal("published new geometry under an earlier revision")
	}
}
