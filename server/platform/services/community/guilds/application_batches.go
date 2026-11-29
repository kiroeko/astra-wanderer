package guilds

import (
	"context"
	"database/sql"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

type ApplicationDecisionBatch struct {
	IDs      []string `json:"application_ids"`
	Decision string   `json:"decision"`
}

type ApplicationTarget struct {
	ID      string
	Account string
}

func NormalizeBatchIDs(ids []string) ([]string, error) {
	if len(ids) < 1 || len(ids) > MaxMembers {
		return nil, ErrInvalid
	}
	for _, id := range ids {
		if !keys.Valid(id, 64) {
			return nil, ErrInvalid
		}
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func (batch *ApplicationDecisionBatch) Normalize() error {
	if batch.Decision != "approve" && batch.Decision != "reject" {
		return ErrInvalid
	}
	var err error
	batch.IDs, err = NormalizeBatchIDs(batch.IDs)
	return err
}

func ApplicationTargets(ctx context.Context, tx *sql.Tx, guild string, ids []string) ([]ApplicationTarget, error) {
	// The account on an application never changes. Read it before acquiring
	// account locks, then the decision will recheck each application under lock.
	rows, err := tx.QueryContext(ctx, `SELECT id, account_id FROM guild_applications
		WHERE guild_id = $1 AND id = ANY($2::varchar[]) ORDER BY id`, guild, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	targets := make([]ApplicationTarget, 0, len(ids))
	for rows.Next() {
		var target ApplicationTarget
		if err := rows.Scan(&target.ID, &target.Account); err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(targets) != len(ids) {
		return nil, ErrNotFound
	}
	return targets, nil
}

func TargetAccounts(targets []ApplicationTarget) []string {
	accounts := make([]string, len(targets))
	for i, target := range targets {
		accounts[i] = target.Account
	}
	return accounts
}

func OrderedAccounts(actor string, applicants []string) []string {
	accounts := slices.Concat(applicants, []string{actor})
	slices.Sort(accounts)
	return slices.Compact(accounts)
}

func (s Repository) DecideApplicationsTx(ctx context.Context, tx *sql.Tx, guild string, targets []ApplicationTarget, decision string) error {
	for _, target := range targets {
		if err := s.DecideApplicationTx(ctx, tx, guild, target.ID, target.Account, decision); err != nil {
			return err
		}
	}
	return nil
}

func (s Repository) ReviewApplications(ctx context.Context, actor, guild string, batch ApplicationDecisionBatch) error {
	if err := batch.Normalize(); err != nil {
		return err
	}
	_, err := inTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		// Gate the applicant lookup, then recheck authorization under the guild lock.
		if err := requireGuildApplicationReviewer(ctx, tx, guild, actor); err != nil {
			return struct{}{}, err
		}
		targets, err := ApplicationTargets(ctx, tx, guild, batch.IDs)
		if err != nil {
			return struct{}{}, err
		}
		if err := lockAccounts(ctx, tx, OrderedAccounts(actor, TargetAccounts(targets))...); err != nil {
			return struct{}{}, err
		}
		if _, err := LockTx(ctx, tx, guild); err != nil {
			return struct{}{}, err
		}
		if err := requireGuildApplicationReviewer(ctx, tx, guild, actor); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, s.DecideApplicationsTx(ctx, tx, guild, targets, batch.Decision)
	})
	return err
}
