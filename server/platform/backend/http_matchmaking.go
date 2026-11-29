package backend

import (
	"context"
	"time"

	matchhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/matchmaking"
)

func (a *API) Matchmaker() *Matchmaker { return a.matcher }

func (a *API) registerMatchmakingRoutes() error {
	if err := matchhttp.RegisterTickets(a.Protect, a.matcher); err != nil {
		return err
	}
	if err := matchhttp.RegisterOccupancy(a.Protect, a.matcher.Occupancy,
		bindGameOperation[EmptyOperationInput, MatchQueueOccupancyView](a, "matchmaking.queues")); err != nil {
		return err
	}
	return matchhttp.RegisterOperatorQueues(a.operator, func(ctx context.Context) (matchQueueReport, error) {
		queues, err := a.matcher.queueReport(ctx)
		return matchQueueReport{Node: a.rooms.node, WindowSeconds: int(matchStatsWindow / time.Second), Queues: queues}, err
	}, a.hostNodes, a.routeHost)
}
