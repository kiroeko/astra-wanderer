package backend

import (
	"encoding/json"
	"testing"
	"time"
)

func TestMatchSelectionKeepsRegionAndMutualLevelConditions(t *testing.T) {
	now := time.Now()
	ticket := func(id, region string, level, gap, minPlayers int, wait time.Duration) *matchTicket {
		return &matchTicket{ID: id, Created: now.Add(-wait), Data: matchData{
			Request: MatchRequest{Region: region, MinPlayers: minPlayers, MaxLevelGap: gap},
			Members: []admissionRef{{Account: id, Character: id}}, LowLevel: level, HighLevel: level,
		}}
	}
	a := ticket("a", "east", 3, 2, 2, time.Second)
	b := ticket("b", "west", 3, 1, 2, time.Second)
	c := ticket("c", "east", 6, 0, 2, time.Second)
	d := ticket("d", "east", 4, 1, 2, time.Second)
	chosen := chooseMatch([]*matchTicket{a, b, c, d}, 2, now)
	if len(chosen) != 2 || chosen[0] != a || chosen[1] != d {
		t.Fatalf("wrong matchmaking pair: %v", chosen)
	}
	solo := ticket("solo", "south", 4, 0, 1, 7*time.Second)
	if chosen := chooseMatch([]*matchTicket{solo}, 8, now); len(chosen) != 0 {
		t.Fatal("minimum-size match formed before the waiting window")
	}
	if chosen := chooseMatch([]*matchTicket{solo}, 8, now.Add(2*time.Second)); len(chosen) != 1 {
		t.Fatal("the allowed minimum-size match did not form after the waiting window")
	}
}

func TestNumericMatchChecksEachSelectedTicket(t *testing.T) {
	now := time.Now()
	max := 5.5
	ticket := func(id string, pace float64, max *float64) *matchTicket {
		r := MatchRequest{MinPlayers: 3, NumericProperties: map[string]float64{"pace": pace}}
		if max != nil {
			r.NumericFilters = map[string]NumericRange{"pace": {Max: max}}
		}
		return &matchTicket{ID: id, Created: now, Data: matchData{Request: r, Members: []admissionRef{{Account: id}}}}
	}
	a := ticket("a", 4.0, nil)
	b := ticket("b", 4.5, &max)
	c := ticket("c", 6.0, nil)
	d := ticket("d", 5.5, nil)
	group := chooseMatch([]*matchTicket{a, b, c, d}, 3, now)
	if len(group) != 3 || group[0] != a || group[1] != b || group[2] != d {
		t.Fatal("the second ticket's range did not filter the third ticket")
	}
	if acceptsNumbers(b.Data.Request.NumericFilters, nil) {
		t.Fatal("missing numeric property passed a range")
	}
	duplicate := b.Data.Request
	separate := 5.5
	duplicate.NumericFilters = map[string]NumericRange{"pace": {Max: &separate}}
	if !sameMatchRequest(b.Data.Request, duplicate) {
		t.Fatal("identical numeric ranges did not deduplicate")
	}
	separate = 5.4
	if sameMatchRequest(b.Data.Request, duplicate) {
		t.Fatal("changed numeric ranges deduplicated")
	}
	var wireMatch MatchRequest
	if err := json.Unmarshal([]byte(`{"numeric_properties":{"pace":null}}`), &wireMatch); err == nil {
		t.Fatal("a null property became zero")
	}
}
