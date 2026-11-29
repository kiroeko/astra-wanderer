package game

import (
	"errors"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func TestCriticalEncounterRequiresCurrentContributor(t *testing.T) {
	results := []encounterResult{{key: "warden", drops: []pendingDrop{{character: "active"}, {character: "revoked"}}}}
	if err := retainActiveCriticalContributors(results, map[string]bool{"active": true}); err != nil {
		t.Fatal(err)
	}
	if len(results[0].drops) != 1 || results[0].drops[0].character != "active" {
		t.Fatalf("inactive contribution survived authorization: %+v", results)
	}
	if err := retainActiveCriticalContributors(results, nil); !errors.Is(err, backend.ErrForbidden) {
		t.Fatalf("encounter with no authorized contributor was accepted: %v", err)
	}
}
