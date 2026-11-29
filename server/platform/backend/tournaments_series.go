package backend

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

func (s *Store) createTournamentSeries(ctx context.Context, operator string, input tournaments.SeriesDefinition) (tournaments.Series, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (tournaments.Series, error) {
		series, created, err := tournaments.CreateSeriesTx(ctx, tx, input)
		if err != nil || !created {
			return series, err
		}
		return series, writeCompletedAudit(ctx, tx, operator, "create_tournament_series", series.ID, map[string]string{
			"key": series.Key, "mode": series.Mode,
		})
	})
}
