package game

import (
	"container/heap"
	"errors"
	"math"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const (
	maxGrowthLevel   = 80
	growthLevelStep  = 10
	growthStages     = maxGrowthLevel/growthLevelStep - 1
	maxGrowthXP      = 1_000_000_000_000
	characterXPTrack = "character"
)

type LevelPrice struct {
	Experience int64 `json:"experience"`
	Gold       int64 `json:"gold"`
}

type GrowthPrices struct {
	Levels           []LevelPrice `json:"levels"`
	BreakthroughGold []int64      `json:"breakthrough_gold"`
}

func defaultGrowthPrices(experience, gold int64, breakthroughs bool) GrowthPrices {
	result := GrowthPrices{Levels: make([]LevelPrice, maxGrowthLevel-1)}
	for i := range result.Levels {
		result.Levels[i] = LevelPrice{Experience: experience + 5*int64(i), Gold: gold + int64(i)}
	}
	if breakthroughs {
		result.BreakthroughGold = make([]int64, growthStages)
		for i := range result.BreakthroughGold {
			result.BreakthroughGold[i] = 10 * (gold + int64(i))
		}
	}
	return result
}

func (p GrowthPrices) valid(breakthroughs bool) bool {
	if len(p.Levels) != maxGrowthLevel-1 || breakthroughs && len(p.BreakthroughGold) != growthStages ||
		!breakthroughs && len(p.BreakthroughGold) != 0 {
		return false
	}
	for _, step := range p.Levels {
		if step.Experience < 1 || step.Experience > 1_000_000 || step.Gold < 1 || step.Gold > 1_000_000 {
			return false
		}
	}
	for _, gold := range p.BreakthroughGold {
		if gold < 1 || gold > 1_000_000 {
			return false
		}
	}
	return true
}

type levelGrowth struct {
	Level        int
	Experience   int64
	Breakthrough int
}

func (g levelGrowth) limit() int {
	return (g.Breakthrough + 1) * growthLevelStep
}

func (g levelGrowth) valid(limit int) bool {
	return g.Level >= 1 && g.Level <= limit && g.Breakthrough >= 0 && g.Breakthrough <= growthStages &&
		g.Experience >= 0 && g.Experience <= maxGrowthXP && (g.Level != limit || g.Experience == 0)
}

func (g levelGrowth) advance(prices GrowthPrices, limit int, added int64) (levelGrowth, int64, int64) {
	total := g.Experience + added
	level := g.Level
	var gold int64
	for level < limit {
		step := prices.Levels[level-1]
		if total < step.Experience {
			break
		}
		total -= step.Experience
		gold += step.Gold
		level++
	}
	next := levelGrowth{Level: level, Breakthrough: g.Breakthrough}
	if level == limit {
		return next, gold, total
	}
	next.Experience = total
	return next, gold, 0
}

type ExperienceMaterialSpec struct {
	Key        string `json:"key"`
	Track      string `json:"track"`
	Experience int64  `json:"experience"`
}

func normalizedCosts(input []assets.ItemStack) ([]assets.ItemStack, error) {
	if len(input) > 32 {
		return nil, assets.ErrInvalid
	}
	result := slices.Clone(input)
	slices.SortFunc(result, func(a, b assets.ItemStack) int {
		if a.Key < b.Key {
			return -1
		}
		if a.Key > b.Key {
			return 1
		}
		return 0
	})
	for i, cost := range result {
		if !validGrowthCost(cost) || i > 0 && result[i-1].Key == cost.Key {
			return nil, assets.ErrInvalid
		}
	}
	return result, nil
}

func experienceFrom(materials []ExperienceMaterialSpec, costs []assets.ItemStack) (int64, error) {
	var total int64
	for _, item := range costs {
		index := slices.IndexFunc(materials, func(material ExperienceMaterialSpec) bool { return material.Key == item.Key })
		if index < 0 {
			return 0, assets.ErrInvalid
		}
		total += item.Quantity * materials[index].Experience
	}
	if total > maxGrowthXP {
		return 0, assets.ErrInvalid
	}
	return total, nil
}

type changePath struct {
	amount int64
	coin   int
}

type changeQueue []changePath

func (q changeQueue) Len() int           { return len(q) }
func (q changeQueue) Less(i, j int) bool { return q[i].amount < q[j].amount }
func (q changeQueue) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *changeQueue) Push(value any)    { *q = append(*q, value.(changePath)) }
func (q *changeQueue) Pop() any {
	last := (*q)[len(*q)-1]
	*q = (*q)[:len(*q)-1]
	return last
}

// makeExperienceChange finds the lowest reachable sum for each residue modulo
// the smallest denomination. Adding that denomination preserves the residue,
// so the largest sum below the cap can be found without iterating to the cap.
func makeExperienceChange(materials []ExperienceMaterialSpec, amount int64) []assets.ItemStack {
	if amount <= 0 || len(materials) == 0 {
		return nil
	}
	coins := slices.Clone(materials)
	slices.SortStableFunc(coins, func(a, b ExperienceMaterialSpec) int { return int(a.Experience - b.Experience) })
	unit := coins[0].Experience
	if amount < unit {
		return nil
	}
	shortest := make([]changePath, unit)
	for i := range shortest {
		shortest[i] = changePath{amount: math.MaxInt64}
	}
	shortest[0].amount = 0
	queue := &changeQueue{{amount: 0}}
	for queue.Len() > 0 {
		path := heap.Pop(queue).(changePath)
		if shortest[path.amount%unit].amount != path.amount {
			continue
		}
		for index, coin := range coins[1:] {
			next := path.amount + coin.Experience
			if residue := next % unit; next <= amount && next < shortest[residue].amount {
				shortest[residue] = changePath{amount: next, coin: index + 1}
				heap.Push(queue, shortest[residue])
			}
		}
	}
	var best int64
	for _, path := range shortest {
		if path.amount <= amount {
			best = max(best, amount-(amount-path.amount)%unit)
		}
	}
	counts := make([]int64, len(coins))
	base := shortest[best%unit].amount
	counts[0] = (best - base) / unit
	for base != 0 {
		index := shortest[base%unit].coin
		counts[index]++
		base -= coins[index].Experience
	}
	// Exchange exact multiples of the smallest denomination for larger ones.
	for i := len(coins) - 1; i > 0; i-- {
		if value := coins[i].Experience; value%unit == 0 {
			counts[i] += counts[0] / (value / unit)
			counts[0] %= value / unit
		}
	}
	var result []assets.ItemStack
	for i, count := range counts {
		if count != 0 {
			result = append(result, assets.ItemStack{Key: coins[i].Key, Quantity: count})
		}
	}
	return result
}

func validateExperienceMaterials(materials []ExperienceMaterialSpec) error {
	tracks := map[string]int64{characterXPTrack: 0, string(assets.LightCone): 0, string(assets.Relic): 0}
	seen := make(map[string]bool, len(materials))
	if len(materials) > 48 {
		return errors.New("too many growth experience materials")
	}
	for _, material := range materials {
		smallest, validTrack := tracks[material.Track]
		if !validTrack || !keys.Valid(material.Key, 64) || seen[material.Key] || material.Experience < 1 || material.Experience > 1_000_000 {
			return errors.New("invalid or repeated growth experience material")
		}
		if smallest == 0 || material.Experience < smallest {
			tracks[material.Track] = material.Experience
		}
		seen[material.Key] = true
	}
	for _, smallest := range tracks {
		if smallest < 1 || smallest > 10_000 {
			return errors.New("each growth track needs a denomination between 1 and 10,000")
		}
	}
	return nil
}
