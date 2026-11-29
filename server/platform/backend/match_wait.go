package backend

import (
	"fmt"
	"sort"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

// MatchWaitStage changes the mode's preferred group size and level spread
// once a ticket has waited long enough. It preserves the request's constraints.
type MatchWaitStage struct {
	AfterSeconds     int  `json:"after_seconds"`
	PreferredPlayers int  `json:"preferred_players"`       // Zero uses the ticket minimum.
	MaxLevelGap      *int `json:"max_level_gap,omitempty"` // Nil permits any level spread; zero requires equal levels.
}

// ValidateMatchWaitStages checks the initial stage and monotonic relaxation.
// An empty schedule uses full-room matching for eight seconds per ticket.
func ValidateMatchWaitStages(stages []MatchWaitStage, capacity int) error {
	for i, stage := range stages {
		if stage.AfterSeconds < 0 || stage.AfterSeconds > 3600 || stage.PreferredPlayers < 0 || stage.PreferredPlayers > capacity ||
			stage.MaxLevelGap != nil && (*stage.MaxLevelGap < 0 || *stage.MaxLevelGap > 10_000) {
			return fmt.Errorf("match wait stage %d has an invalid wait, player preference or level gap: %w", i, ErrInvalid)
		}
		if i == 0 {
			if stage.AfterSeconds != 0 {
				return fmt.Errorf("the first match wait stage must start at zero seconds: %w", ErrInvalid)
			}
			continue
		}
		previous := stages[i-1]
		if stage.AfterSeconds <= previous.AfterSeconds || stage.PreferredPlayers > previous.PreferredPlayers ||
			stage.MaxLevelGap != nil && (previous.MaxLevelGap == nil || *stage.MaxLevelGap < *previous.MaxLevelGap) {
			return fmt.Errorf("match wait stage %d must increase the wait without tightening preferences: %w", i, ErrInvalid)
		}
	}
	return nil
}

func cloneMatchWaitStages(stages []MatchWaitStage) []MatchWaitStage {
	if len(stages) == 0 {
		return nil
	}
	cloned := make([]MatchWaitStage, len(stages))
	for i, stage := range stages {
		cloned[i] = stage
		if stage.MaxLevelGap != nil {
			gap := *stage.MaxLevelGap
			cloned[i].MaxLevelGap = &gap
		}
	}
	return cloned
}

const unrestrictedMatchGap = -1

func matchWaitRequirements(ticket *matchmaking.Ticket, capacity int, age time.Duration, stages []MatchWaitStage) (players, gap int) {
	players, gap = ticket.Data.Request.MinPlayers, ticket.Data.Request.MaxLevelGap
	if gap == 0 {
		gap = unrestrictedMatchGap // The request uses zero for an unspecified hard gap.
	}
	if len(stages) == 0 {
		if age < 8*time.Second {
			players = max(players, capacity)
		}
		return players, gap
	}
	index := sort.Search(len(stages), func(i int) bool {
		return time.Duration(stages[i].AfterSeconds)*time.Second > age
	})
	stage := stages[max(0, index-1)]
	players = max(players, stage.PreferredPlayers)
	if stage.MaxLevelGap != nil {
		gap = tightestMatchGap(gap, *stage.MaxLevelGap)
	}
	return players, gap
}

func tightestMatchGap(first, second int) int {
	if first == unrestrictedMatchGap {
		return second
	}
	if second == unrestrictedMatchGap {
		return first
	}
	return min(first, second)
}
