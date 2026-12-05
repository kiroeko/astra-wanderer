package leveling

import (
	"container/heap"
	"errors"
	"math"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const (
	MaxLevel       = 80
	LevelStep      = 10
	Stages         = MaxLevel/LevelStep - 1
	MaxExperience  = 1_000_000_000_000
	CharacterTrack = "character"
)

type LevelPrice struct {
	Experience int64 `json:"experience"`
	Gold       int64 `json:"gold"`
}

type Prices struct {
	Levels           []LevelPrice `json:"levels"`
	BreakthroughGold []int64      `json:"breakthrough_gold"`
}

func DefaultPrices(experience, gold int64, breakthroughs bool) Prices {
	result := Prices{Levels: make([]LevelPrice, MaxLevel-1)}
	for i := range result.Levels {
		result.Levels[i] = LevelPrice{Experience: experience + 5*int64(i), Gold: gold + int64(i)}
	}
	if breakthroughs {
		result.BreakthroughGold = make([]int64, Stages)
		for i := range result.BreakthroughGold {
			result.BreakthroughGold[i] = 10 * (gold + int64(i))
		}
	}
	return result
}

func (p Prices) Valid(breakthroughs bool) bool {
	if len(p.Levels) != MaxLevel-1 || breakthroughs && len(p.BreakthroughGold) != Stages ||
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

type Progress struct {
	Level        int
	Experience   int64
	Breakthrough int
}

func (g Progress) Limit() int {
	return (g.Breakthrough + 1) * LevelStep
}

func (g Progress) Valid(limit int) bool {
	return g.Level >= 1 && g.Level <= limit && g.Breakthrough >= 0 && g.Breakthrough <= Stages &&
		g.Experience >= 0 && g.Experience <= MaxExperience && (g.Level != limit || g.Experience == 0)
}

func (g Progress) advance(prices Prices, limit int, added int64) (Progress, int64, int64) {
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
	next := Progress{Level: level, Breakthrough: g.Breakthrough}
	if level == limit {
		return next, gold, total
	}
	next.Experience = total
	return next, gold, 0
}

type Upgrade struct {
	Progress   Progress
	Gold       int64
	Experience int64
	Change     []assets.ItemStack
}

// PlanUpgrade determines the entire exchange before any materials are consumed.
func (g Progress) PlanUpgrade(prices Prices, limit int, added int64, materials []Material) (Upgrade, bool) {
	next, gold, overflow := g.advance(prices, limit, added)
	if next.Level <= g.Level {
		return Upgrade{}, false
	}
	return Upgrade{Progress: next, Gold: gold, Experience: added - overflow, Change: MakeChange(materials, overflow)}, true
}

type Material struct {
	Key        string `json:"key"`
	Track      string `json:"track"`
	Experience int64  `json:"experience"`
}

func NormalizeCosts(input []assets.ItemStack) ([]assets.ItemStack, error) {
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
		if !ValidCost(cost) || i > 0 && result[i-1].Key == cost.Key {
			return nil, assets.ErrInvalid
		}
	}
	return result, nil
}

func ExperienceFrom(materials []Material, costs []assets.ItemStack) (int64, error) {
	var total int64
	for _, item := range costs {
		index := slices.IndexFunc(materials, func(material Material) bool { return material.Key == item.Key })
		if index < 0 {
			return 0, assets.ErrInvalid
		}
		total += item.Quantity * materials[index].Experience
	}
	if total > MaxExperience {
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

// MakeChange finds the lowest reachable sum for each residue modulo
// the smallest denomination. Adding that denomination preserves the residue,
// so the largest sum below the cap can be found without iterating to the cap.
func MakeChange(materials []Material, amount int64) []assets.ItemStack {
	if amount <= 0 || len(materials) == 0 {
		return nil
	}
	coins := slices.Clone(materials)
	slices.SortStableFunc(coins, func(a, b Material) int { return int(a.Experience - b.Experience) })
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
	if slices.ContainsFunc(counts, func(count int64) bool { return count > assets.StackLimit }) {
		counts = boundedExperienceChange(coins, best, assets.StackLimit)
	}
	var result []assets.ItemStack
	for i, count := range counts {
		if count != 0 {
			result = append(result, assets.ItemStack{Key: coins[i].Key, Quantity: count})
		}
	}
	return result
}

type changeDenomination struct {
	value    int64
	limit    int64
	capacity int64
	divisor  int64
	first    int
	end      int
}

// boundedExperienceChange searches below the unbounded optimum. The capacity
// and greatest common divisor of the remaining denominations bound each branch.
func boundedExperienceChange(coins []Material, amount, stackLimit int64) []int64 {
	var denominations []changeDenomination
	var capacity, divisor int64
	for first := 0; first < len(coins); {
		end := first + 1
		value := coins[first].Experience
		for end < len(coins) && coins[end].Experience == value {
			end++
		}
		limit := int64(end-first) * stackLimit
		capacity += value * limit
		divisor = changeGCD(divisor, value)
		denominations = append(denominations, changeDenomination{value, limit, capacity, divisor, first, end})
		first = end
	}
	amount = min(capacity, amount)
	amount -= amount % divisor
	current := make([]int64, len(denominations))
	best := make([]int64, len(denominations))
	var credited int64
	var search func(int, int64)
	search = func(i int, remaining int64) {
		used := amount - remaining
		coin := denominations[i]
		maxChange := min(coin.capacity, remaining-remaining%coin.divisor)
		if used+maxChange <= credited {
			return
		}
		if maxChange == coin.capacity {
			for j := 0; j <= i; j++ {
				current[j] = denominations[j].limit
			}
			credited = used + maxChange
			copy(best, current)
			return
		}
		if i == 0 {
			current[0] = maxChange / coin.value
			credited = used + maxChange
			copy(best, current)
			return
		}
		for count := min(coin.limit, remaining/coin.value); count >= 0; count-- {
			next := remaining - count*coin.value
			if amount-next+denominations[i-1].capacity <= credited {
				break
			}
			current[i] = count
			search(i-1, next)
			if credited == used+maxChange {
				return
			}
		}
	}
	search(len(denominations)-1, amount)
	counts := make([]int64, len(coins))
	for i, coin := range denominations {
		count := best[i]
		for j := coin.first; j < coin.end; j++ {
			counts[j] = min(count, stackLimit)
			count -= counts[j]
		}
	}
	return counts
}

func changeGCD(first, second int64) int64 {
	for second != 0 {
		first, second = second, first%second
	}
	return first
}

func ValidateMaterials(materials []Material) error {
	tracks := map[string]int64{CharacterTrack: 0, string(assets.LightCone): 0, string(assets.Relic): 0}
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
func ValidCost(cost assets.ItemStack) bool {
	return keys.Valid(cost.Key, 64) && cost.Quantity >= 1 && cost.Quantity <= 1_000_000
}

func ValidRarity(rarity int) bool { return rarity == 4 || rarity == 5 }

func ValidBreakthroughCosts(costs [][]assets.ItemStack) bool {
	if len(costs) != Stages {
		return false
	}
	for _, cost := range costs {
		if _, err := NormalizeCosts(cost); err != nil || len(cost) == 0 {
			return false
		}
	}
	return true
}

func DefaultBreakthroughCosts(key string) [][]assets.ItemStack {
	result := make([][]assets.ItemStack, Stages)
	for i := range result {
		result[i] = []assets.ItemStack{{Key: key, Quantity: int64(i + 1)}}
	}
	return result
}
