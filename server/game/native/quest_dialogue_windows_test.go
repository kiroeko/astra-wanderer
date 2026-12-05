//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func TestPostgresPausedSideDialogueResumesAfterMainQuest(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	store, work, bin, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	raw, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	delete(settings["host"].(map[string]any), "udp_ca")
	const side, main = "trail-conversation", "trail-chapter"
	settings["gameplay"].(map[string]any)["quests"] = []quests.Definition{
		{Key: "first-steps", Name: "Tutorial", Kind: "main", AutoAccept: true, Required: true,
			Area: &quests.Area{Mode: "expedition", Bounds: combat.ActivityBounds{
				Min: combat.SpawnPosition{X: -1600, Z: -1600}, Max: combat.SpawnPosition{X: 1600, Z: 1600}}},
			Steps: []quests.Step{{Key: "waypoint", Text: "Arrive", Mode: "expedition", Scene: "opening", Dialogue: "welcome"}}},
		{Key: side, Name: "Trail conversation", Kind: "side", Entry: &quests.Entry{Trigger: quests.EnterOnAccept},
			Steps: []quests.Step{{Key: "talk", Text: "Side dialogue", Mode: "expedition", Scene: "guide", Dialogue: "second-line"}}},
		{Key: main, Name: "Trail chapter", Kind: "main", Entry: &quests.Entry{Trigger: quests.EnterInteract,
			Location: &quests.EntryLocation{Mode: "expedition", Radius: 650, Interaction: "chapter-start"}},
			Steps: []quests.Step{{Key: "story", Text: "Main dialogue", Mode: "expedition", Scene: "story", Dialogue: "story-line"}}},
	}
	raw, err = json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, raw, 0600); err != nil {
		t.Fatal(err)
	}
	origin, host := startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text())
	fixture := dungeonRewardFixture{ctx: ctx, store: store, origin: origin, work: work, binary: bin, config: config, host: host}
	pilot := fixture.createPilot(t)
	token := pilot.session.AccessToken
	type continued struct {
		Grant    admission.Grant
		Dialogue *game.QuestDialogue
	}
	var entry continued
	fixture.call(t, http.MethodPost, "/v1/player-save/continue", token, struct{}{}, &entry, http.StatusOK)
	link, _, _ := joinCampaignFixture(t, ctx, testSockets(t), entry.Grant, nil)
	base := "/v1/rooms/" + entry.Grant.Room.ID + "/quests/"
	var sideBefore, story quests.View
	fixture.call(t, http.MethodPut, "/v1/quests/"+side, token, nil, &sideBefore, http.StatusOK)
	fixture.call(t, http.MethodPut, base+side+"/steps/talk/dialogue", token,
		map[string]any{"character_id": pilot.character, "attempt": sideBefore.Attempt}, nil, http.StatusOK)
	var before game.PlayerSave
	fixture.call(t, http.MethodGet, "/v1/player-save", token, nil, &before, http.StatusOK)
	if before.Dialogue == nil || before.Dialogue.Quest != side || before.Dialogue.Node != "second-line" {
		t.Fatalf("the original side dialogue could not be resumed: %+v", before.Dialogue)
	}
	fixture.call(t, http.MethodPut, "/v1/quests/"+main, token, nil, &story, http.StatusOK)
	storyBody := map[string]any{"character_id": pilot.character, "attempt": story.Attempt}
	fixture.call(t, http.MethodPut, base+main+"/participation", token,
		map[string]any{"character_id": pilot.character, "attempt": story.Attempt, "interaction_key": "chapter-start"}, nil, http.StatusOK)
	fixture.call(t, http.MethodPut, base+main+"/steps/story/dialogue", token, storyBody, nil, http.StatusOK)
	fixture.call(t, http.MethodPut, base+main+"/steps/story/complete", token, storyBody, nil, http.StatusOK)
	fixture.call(t, http.MethodDelete, "/v1/personal-worlds/"+entry.Grant.Room.WorldID+"/presence/"+pilot.character,
		token, nil, nil, http.StatusNoContent)
	if err := link.Close(); err != nil {
		t.Fatal(err)
	}
	var reopened continued
	fixture.call(t, http.MethodPost, "/v1/player-save/continue", token, struct{}{}, &reopened, http.StatusOK)
	var after game.PlayerSave
	fixture.call(t, http.MethodGet, "/v1/player-save", token, nil, &after, http.StatusOK)
	if reopened.Dialogue == nil || reopened.Dialogue.Quest != side || reopened.Dialogue.Node != "second-line" ||
		len(after.ActiveQuests) != 1 || after.ActiveQuests[0].Key != side || !after.ActiveQuests[0].Playing {
		t.Fatalf("continued game did not restore the paused side dialogue: dialogue=%+v, active=%+v",
			reopened.Dialogue, after.ActiveQuests)
	}
}
