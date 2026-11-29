package backend

import (
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/rankings"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

func (a *API) registerOperatorRankingRoutes() {
	a.registerOperatorScoreboardRoutes()
	a.registerOperatorModeWinsRoutes()
	a.operator("GET /v1/admin/rankings/tournaments", "rankings.read", a.operatorTournamentDirectory)
}

func (a *API) operatorTournamentDirectory(w http.ResponseWriter, r *http.Request, _ Identity) error {
	limit, err := rankings.Limit(r, 32)
	if err != nil || limit < 1 || limit > 100 {
		return ErrInvalid
	}
	page, err := a.store.Tournaments.List(r.Context(), tournaments.Filter{}, r.URL.Query().Get("after"), limit)
	return Respond(w, page, err)
}
