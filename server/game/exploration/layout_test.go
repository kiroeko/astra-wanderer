package exploration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestLargePortalCatalogStaysOutOfAdmission(t *testing.T) {
	layouts, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	forest := &layouts[0]
	prototype := forest.Portals[0]
	for i := range 5000 {
		portal := prototype
		portal.Key = fmt.Sprintf("door-%04d", i)
		portal.Position = Point{X: int32(i%100)*90 - 15_000, Z: int32(i/100)*90 + 10_000}
		forest.Portals = append(forest.Portals, portal)
	}
	forest.RecordGrid = &netcode.RecordGrid{CellSize: 2000, Radius: 2}
	data, err := json.Marshal(map[string]any{"format_version": 1, "maps": layouts})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "layouts.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	m := loaded[0]
	view, err := m.View()
	if err != nil {
		t.Fatal(err)
	}
	if view.CellSize != m.InterestGrid().CellSize {
		t.Fatalf("prediction uses cell size %d; AOI uses %d", view.CellSize, m.InterestGrid().CellSize)
	}
	public, err := json.Marshal(view)
	if err != nil || bytes.Contains(public, []byte("portals")) || len(public) > 1024 {
		t.Fatalf("public admission unexpectedly contains a portal catalog (%d bytes): %v", len(public), err)
	}
	records, err := m.PortalRecords()
	if err != nil || len(records) != 5001 || *m.RecordGrid != forest.InterestGrid() {
		t.Fatalf("lost regional catalog or grid: %d portals, %v", len(records), err)
	}
	last := records[len(records)-1]
	portal, found := m.Portal("door-4999")
	if !found || last.X != portal.Position.X || last.Z != portal.Position.Z ||
		!bytes.Contains(last.Record.Data, []byte(portal.Key)) || bytes.Contains(last.Record.Data, []byte("arrival")) {
		t.Fatalf("wrong public or authoritative portal: %+v %s", portal, last.Record.Data)
	}
}

func TestRangedSkillActionsSurviveRoomInitialAndAdmission(t *testing.T) {
	layouts, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		skills RangedSkills
	}{
		{name: "omitted uses defaults"},
		{name: "explicit empty disables projectiles", skills: RangedSkills{}},
		{name: "additional authored skill", skills: RangedSkills{12: {
			Key: "firebolt", RequiresGrant: true, Speed: 6_000, LifetimeMS: 1_000, CooldownMS: 250, Damage: 20,
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			layout := layouts[0]
			layout.RangedSkills = tc.skills
			want := tc.skills
			if want == nil {
				want = DefaultRangedSkills()
			}
			initial, err := layout.RoomInitial()
			if err != nil {
				t.Fatal(err)
			}
			var restored Layout
			if err := json.Unmarshal(initial, &restored); err != nil {
				t.Fatal(err)
			}
			view, err := layout.View()
			same := func(a, b RangedSkill) bool { return reflect.DeepEqual(a, b) }
			if err != nil || restored.RangedSkills == nil || !maps.EqualFunc(restored.ProjectileSkills(), want, same) || !maps.EqualFunc(view.RangedSkills, want, same) {
				t.Fatalf("projectile definitions were changed in room initial or admission: %v / %v, want %v: %v", restored.RangedSkills, view.RangedSkills, want, err)
			}
		})
	}
}
