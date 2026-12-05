package game

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
)

func TestMainQuestDungeonCannotContainAnimatedDialogue(t *testing.T) {
	maps, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	layouts := make(map[string]*exploration.Layout, len(maps))
	for i := range maps {
		layouts[maps[i].Key] = &maps[i]
	}
	questLayout, err := layouts["skyway"].WithStartingBeacon()
	if err != nil {
		t.Fatal(err)
	}
	layouts["skyway"] = &questLayout
	templates, err := roles.NewTemplateCatalog([]roles.TemplateSpec{{Key: "starter", Name: "Starter", Initial: json.RawMessage(`{"level":1}`)}})
	if err != nil {
		t.Fatal(err)
	}
	start, err := NewPlayerStart(templates, "starter", *layouts["expedition"])
	if err != nil {
		t.Fatal(err)
	}
	quest := quests.Definition{Key: "story-dungeon", Name: "Story dungeon", Kind: "main", RoomVariant: "skyway", Dungeon: &dungeons.Rule{},
		Entry: &quests.Entry{Trigger: quests.EnterInteract, Location: &quests.EntryLocation{Mode: "expedition", Interaction: "entrance", Position: start.position, Radius: 300}},
		Steps: []quests.Step{{Key: "scene", Text: "Listen", Mode: "expedition", Scene: "entrance", Dialogue: "first"},
			{Key: "clear", Text: "Complete challenge", Mode: "skyway", DungeonClear: true}}}
	if _, err := start.WithQuests(append(quests.Clone(start.quests), quest), layouts); err != nil {
		t.Fatal(err)
	}
	points := questLayout.RevivalPoints
	questLayout.RevivalPoints = nil
	if _, err := start.WithQuests(append(quests.Clone(start.quests), quest), layouts); err == nil || !strings.Contains(err.Error(), "system-unlocked revival beacon") {
		t.Fatalf("accepted a task map without an active beacon: %v", err)
	}
	questLayout.RevivalPoints = points
	quest.Steps[0].Mode = "skyway"
	if _, err := start.WithQuests(append(quests.Clone(start.quests), quest), layouts); err == nil || !strings.Contains(err.Error(), `"scene"`) {
		t.Fatalf("accepted an animated dialogue inside its dungeon: %v", err)
	}
}
