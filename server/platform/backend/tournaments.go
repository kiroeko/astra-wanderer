package backend

import (
	tournamenthttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

func (a *API) registerTournamentRoutes() error {
	if err := tournamenthttp.RegisterPlayers(a.Protect, a.store.tournamentPlayers, tournamenthttp.Operations{
		Directory: bindGameOperation[TournamentDirectoryHookInput, tournaments.Directory](a, "tournaments.directory"),
		Ranks:     bindGameOperation[RankPageHookInput, tournaments.RankPage](a, "tournaments.ranks"),
		Around:    bindGameOperation[RankPageHookInput, tournaments.RankPage](a, "tournaments.around"),
		Lookup:    bindGameOperation[RankLookupHookInput, tournaments.RankPage](a, "tournaments.lookup"),
		Enter:     bindGameChange[RankScopeHookInput](a, "tournaments.join"),
	}); err != nil {
		return err
	}
	return tournamenthttp.RegisterOperator(a.operator, a.store.tournamentAdmin, func(modeKey string, scoring tournaments.ScoringKind) bool {
		mode, exists := a.rooms.modes[modeKey]
		return exists && (scoring == tournaments.Scores || mode.Ranked)
	})
}
