package leveling

import (
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func TestPlanUpgradeSettlesLevelsGoldAndChangeTogether(t *testing.T) {
	prices := DefaultPrices(20, 3, true)
	materials := []Material{{Key: "experience", Experience: 4}}
	start := Progress{Level: 1, Experience: 5}
	if _, ok := start.PlanUpgrade(prices, 10, 12, materials); ok {
		t.Fatal("an upgrade was offered without enough experience for one level")
	}
	got, ok := start.PlanUpgrade(prices, 10, 46, materials)
	if !ok || got.Progress != (Progress{Level: 3, Experience: 6}) ||
		got.Gold != 7 || got.Experience != 46 || len(got.Change) != 0 {
		t.Fatalf("wrong result before the cap: %+v", got)
	}
	got, ok = start.PlanUpgrade(prices, 3, 46, materials)
	if !ok || got.Progress != (Progress{Level: 3}) || got.Gold != 7 || got.Experience != 40 ||
		!slices.Equal(got.Change, []assets.ItemStack{{Key: "experience", Quantity: 1}}) {
		t.Fatalf("wrong result with capped levels and rounded-down change: %+v", got)
	}
}

func TestExperienceChangeFitsTheMaterialStacks(t *testing.T) {
	materials := []Material{
		{Key: "xp-small", Experience: 25},
		{Key: "xp-large", Experience: 101},
	}
	for _, tc := range []struct {
		name         string
		input, total int64
	}{
		{"exact after exchanging between stacks", 100829, 100829},
		{"maximum inventory capacity", 200000, 999 * (25 + 101)},
		{"unrepresentable remainder rounds down", 26, 25},
	} {
		t.Run(tc.name, func(t *testing.T) {
			change := MakeChange(materials, tc.input)
			denominations := map[string]int64{"xp-small": 25, "xp-large": 101}
			var total int64
			for _, item := range change {
				if item.Quantity <= 0 || item.Quantity > assets.StackLimit || denominations[item.Key] == 0 {
					t.Fatalf("invalid change stack: %+v", item)
				}
				total += item.Quantity * denominations[item.Key]
			}
			if total != tc.total {
				t.Fatalf("made %d experience of change, want %d: %+v", total, tc.total, change)
			}
		})
	}
}

func TestBoundedExperienceChangeMatchesExhaustiveSearch(t *testing.T) {
	coins := []Material{{Experience: 6}, {Experience: 6}, {Experience: 11}, {Experience: 19}}
	const limit = int64(3)
	for amount := int64(1); amount < 135; amount++ {
		var best int64
		for a := int64(0); a <= 2*limit; a++ {
			for b := int64(0); b <= limit; b++ {
				for c := int64(0); c <= limit; c++ {
					if total := 6*a + 11*b + 19*c; total <= amount {
						best = max(best, total)
					}
				}
			}
		}
		var got int64
		for i, count := range boundedExperienceChange(coins, amount, limit) {
			if count < 0 || count > limit {
				t.Fatalf("invalid count %d for %d experience of change", count, amount)
			}
			got += count * coins[i].Experience
		}
		if got != best {
			t.Fatalf("made change of %d, want %d for amount %d", got, best, amount)
		}
	}
}
