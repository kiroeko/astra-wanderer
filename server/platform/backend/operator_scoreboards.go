package backend

import (
	"net/http"

	app "github.com/kiroeko/astra-wanderer/server/platform/application/scoreboards"
	scoreboardhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/scoreboards"
)

func (a *API) registerOperatorScoreboardRoutes() {
	scoreboardhttp.RegisterOperatorScoreboardRoutes(a.mux,
		func(pattern, permission string, endpoint scoreboardhttp.OperatorEndpoint) http.Handler {
			return a.operatorHandler(pattern, permission, endpoint)
		}, app.NewModeration(a.store.db))
}
