//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestDungeonGuardProgressSurvivesReplayCheckpoint(t *testing.T) {
	lib := expeditionLibrary(t)
	layout := residencyLayout(2)
	layout.DungeonTargets = []uint32{1, 3}
	newWorld := func() *formationExpedition {
		t.Helper()
		world, err := lib.NewFormationExpedition(&layout)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = world.Close() })
		w := world.(*formationExpedition)
		if err := w.ConfigureRoom(netcode.DefaultRoomConfig()); err != nil {
			t.Fatal(err)
		}
		return w
	}
	first := newWorld()
	if _, err := first.Step(netcode.TickInput{Tick: 1}, nil); err != nil {
		t.Fatal(err)
	}
	part := netcode.Frame{Events: []netcode.WorldEvent{
		{Kind: ArenaDefeatedEvent, Target: ArenaNPC},
		{Kind: ArenaDefeatedEvent, Target: ArenaNPC + 1},
		{Kind: ArenaDefeatedEvent, Target: ArenaNPC},
	}}
	first.progressDungeon(1, &part)
	if len(part.Events) != 3 || first.dungeon.ClearedAt != 0 || len(first.dungeon.Defeated) != 1 {
		t.Fatal("a duplicate or off-objective guard cleared the dungeon")
	}
	checkpoint, err := first.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	second := newWorld()
	if err := second.RestoreReplayState(checkpoint); err != nil {
		t.Fatal(err)
	}
	last := netcode.Frame{Events: []netcode.WorldEvent{{Kind: ArenaDefeatedEvent, Target: ArenaNPC + 2}}}
	second.progressDungeon(2, &last)
	if len(last.Events) != 2 || last.Events[1].Kind != combat.DungeonClearedEvent || second.dungeon.ClearedAt != 2 {
		t.Fatal("the remaining objective did not clear the restored dungeon")
	}
	second.progressDungeon(3, &last)
	if len(last.Events) != 2 {
		t.Fatal("a completed dungeon emitted another completion")
	}
}
