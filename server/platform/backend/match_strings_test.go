package backend

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestMatchStringSelectionChecksEveryPair(t *testing.T) {
	now := time.Unix(100, 0)
	anchor := queuedParty("anchor", 1, 3, now)
	second := queuedParty("second", 1, 3, now)
	wrongRole := queuedParty("wrong-role", 1, 3, now)
	missingLocale := queuedParty("missing-locale", 1, 3, now)
	match := queuedParty("match", 1, 3, now)
	anchor.Data.Request.StringProperties = map[string]string{"role": "healer", "locale": "zh"}
	anchor.Data.Request.StringFilters = map[string][]string{"role": {"fighter", "scout"}}
	second.Data.Request.StringProperties = map[string]string{"role": "scout", "locale": "zh"}
	second.Data.Request.StringFilters = map[string][]string{"locale": {"zh"}, "role": {"healer", "scout"}}
	wrongRole.Data.Request.StringProperties = map[string]string{"role": "fighter", "locale": "zh"}
	missingLocale.Data.Request.StringProperties = map[string]string{"role": "scout"}
	match.Data.Request.StringProperties = map[string]string{"role": "scout", "locale": "zh"}
	match.Data.Request.StringFilters = map[string][]string{"role": {"healer", "scout"}}
	queue := []*matchmaking.Ticket{anchor, second, wrongRole, missingLocale, match}
	if got := chooseMatch(queue, 3, now); !slices.Equal(got, []*matchmaking.Ticket{anchor, second, match}) {
		t.Fatalf("selection ignored another candidate's filters: %v", got)
	}
	if got := chooseMatch([]*matchmaking.Ticket{anchor, second, missingLocale}, 3, now); len(got) != 0 {
		t.Fatalf("an omitted locale passed an explicit filter: %v", got)
	}
}

func TestMatchStringDeclarationsAndCanonicalSets(t *testing.T) {
	rules := map[string][]string{"role": {"scout", "fighter"}, "locale": nil}
	if err := ValidateMatchStringProperties(rules); err != nil {
		t.Fatal(err)
	}
	clone := cloneMatchStringProperties(rules)
	clone["role"][0] = "changed"
	if rules["role"][0] != "scout" || clone["locale"] == nil {
		t.Fatal("public rules share enum values or encode a null unrestricted declaration")
	}
	for _, rules := range []map[string][]string{
		{"Role": nil},
		{"role": {"fighter", "fighter"}},
		{"role": {strings.Repeat("a", 49)}},
	} {
		if err := ValidateMatchStringProperties(rules); err == nil {
			t.Fatalf("invalid string declaration accepted: %+v", rules)
		}
	}
	original := []string{"scout", "fighter", "scout"}
	request := matchmaking.Request{StringFilters: map[string][]string{"role": original}}
	if err := normalizeMatchStrings(Mode{StringProperties: rules}, &request); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(request.StringFilters["role"], []string{"fighter", "scout"}) || original[0] != "scout" {
		t.Fatalf("filter set changed the call input or kept repeated values: %+v %v", request, original)
	}
}
