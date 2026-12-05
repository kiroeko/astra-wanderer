package objectives

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

func ValidArchive(tallies []Tally, stats []Statistic) bool {
	objectives := make(map[string]bool, len(tallies))
	for _, tally := range tallies {
		if !keys.Valid(tally.Key, 64) || objectives[tally.Key] || tally.Count < 1 || tally.Count > maxObjectiveTarget ||
			tally.CompletedAt != nil && tally.CompletedAt.IsZero() {
			return false
		}
		if claim := tally.Claim; claim != nil && (claim.Key != tally.Key || claim.ClaimedAt.IsZero() ||
			tally.CompletedAt == nil || claim.ClaimedAt.Before(*tally.CompletedAt) || !claim.validDelivery()) {
			return false
		}
		objectives[tally.Key] = true
	}
	statistics := make(map[Scope]bool, len(stats))
	for _, stat := range stats {
		if stat.Total < 1 || !stat.Scope.valid() || statistics[stat.Scope] {
			return false
		}
		statistics[stat.Scope] = true
	}
	return true
}

func ImportTx(ctx context.Context, tx *sql.Tx, account string, tallies []Tally, stats []Statistic) error {
	for _, query := range []string{
		`DELETE FROM player_objective_progress WHERE account_id=$1`,
		`DELETE FROM player_stat_counts WHERE account_id=$1`,
	} {
		if _, err := tx.ExecContext(ctx, query, account); err != nil {
			return err
		}
	}
	for _, tally := range tallies {
		var claim []byte
		if tally.Claim != nil {
			var err error
			claim, err = json.Marshal(tally.Claim)
			if err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_objective_progress (account_id,objective_key,progress,completed_at,claim_receipt)
			VALUES ($1,$2,$3,$4,$5::jsonb)`, account, tally.Key, tally.Count, tally.CompletedAt, claim); err != nil {
			return err
		}
	}
	for _, stat := range stats {
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_stat_counts (account_id,event_kind,map_key,source_key,total)
			VALUES ($1,$2,$3,$4,$5)`, account, stat.Event, stat.Map, stat.Source, stat.Total); err != nil {
			return err
		}
	}
	return nil
}
