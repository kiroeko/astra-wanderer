package backend

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
)

type guildApplicationDecisionBatch struct {
	IDs      []string `json:"application_ids"`
	Decision string   `json:"decision"`
}

type guildApplicationSubmissionBatch struct {
	Applications []GuildApplication `json:"applications"`
}

type guildApplicationTarget struct {
	id      string
	account string
}

func normalizeGuildApplicationBatchIDs(ids []string) ([]string, error) {
	if len(ids) < 1 || len(ids) > maxGuildMembers {
		return nil, ErrInvalid
	}
	for _, id := range ids {
		if !ValidKey(id, 64) {
			return nil, ErrInvalid
		}
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func (batch *guildApplicationDecisionBatch) normalize() error {
	if batch.Decision != "approve" && batch.Decision != "reject" {
		return ErrInvalid
	}
	var err error
	batch.IDs, err = normalizeGuildApplicationBatchIDs(batch.IDs)
	return err
}

func readGuildApplicationTargets(ctx context.Context, tx *sql.Tx, guild string, ids []string) ([]guildApplicationTarget, error) {
	// The account on an application never changes. Read it before acquiring
	// account locks, then the decision will recheck each application under lock.
	rows, err := tx.QueryContext(ctx, `SELECT id, account_id FROM guild_applications
		WHERE guild_id = $1 AND id = ANY($2::varchar[]) ORDER BY id`, guild, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	targets := make([]guildApplicationTarget, 0, len(ids))
	for rows.Next() {
		var target guildApplicationTarget
		if err := rows.Scan(&target.id, &target.account); err != nil {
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

func guildApplicationTargetAccounts(targets []guildApplicationTarget) []string {
	accounts := make([]string, len(targets))
	for i, target := range targets {
		accounts[i] = target.account
	}
	return accounts
}

func orderedGuildApplicationAccounts(actor string, applicants []string) []string {
	accounts := slices.Concat(applicants, []string{actor})
	slices.Sort(accounts)
	return slices.Compact(accounts)
}

func decideGuildApplications(ctx context.Context, tx *sql.Tx, guild string, targets []guildApplicationTarget, decision string) error {
	for _, target := range targets {
		if err := decideGuildApplication(ctx, tx, guild, target.id, target.account, decision); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) reviewGuildApplications(ctx context.Context, actor, guild string, batch guildApplicationDecisionBatch) error {
	if err := batch.normalize(); err != nil {
		return err
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		// Gate the applicant lookup, then recheck authorization under the guild lock.
		if err := requireGuildApplicationReviewer(ctx, tx, guild, actor); err != nil {
			return struct{}{}, err
		}
		targets, err := readGuildApplicationTargets(ctx, tx, guild, batch.IDs)
		if err != nil {
			return struct{}{}, err
		}
		if err := lockAccounts(ctx, tx, orderedGuildApplicationAccounts(actor, guildApplicationTargetAccounts(targets))...); err != nil {
			return struct{}{}, err
		}
		if _, err := lockGuild(ctx, tx, guild); err != nil {
			return struct{}{}, err
		}
		if err := requireGuildApplicationReviewer(ctx, tx, guild, actor); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, decideGuildApplications(ctx, tx, guild, targets, batch.Decision)
	})
	return err
}

func (a *API) reviewGuildApplicationBatch(w http.ResponseWriter, r *http.Request, actor Identity) error {
	guild := r.PathValue("guild")
	if !ValidKey(guild, 64) {
		return ErrInvalid
	}
	var command guildApplicationDecisionBatch
	if err := ReadJSON(w, r, &command); err != nil {
		return err
	}
	target := GuildTargetHookInput{guild}
	input := GuildApplicationBatchReviewHookInput{target, command.IDs, command.Decision}
	err := runGameRESTEmpty(a, r, actor, "guilds.applications.review_batch", input,
		func(ctx context.Context, projected GuildApplicationBatchReviewHookInput) error {
			if projected.GuildTargetHookInput != target || !slices.Equal(projected.IDs, command.IDs) {
				return ErrInvalid
			}
			return a.store.reviewGuildApplications(ctx, actor.ID, guild, guildApplicationDecisionBatch{IDs: command.IDs, Decision: projected.Decision})
		})
	return emptyResponse(w, err)
}

func (a *API) decideOperatorGuildApplicationBatch(w http.ResponseWriter, r *http.Request, actor Identity) error {
	guild := r.PathValue("guild")
	var input struct {
		guildApplicationDecisionBatch
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if !ValidKey(guild, 64) {
		return ErrInvalid
	}
	command := input.guildApplicationDecisionBatch
	if err := command.normalize(); err != nil {
		return err
	}
	ctx := r.Context()
	_, err := recordOperatorChange(ctx, a.store, actor, operatorGuildWrite, r.Header.Get("Idempotency-Key"),
		"decide_guild_applications", guild, input.Reason, command, func(tx *sql.Tx) (struct{}, error) {
			targets, err := readGuildApplicationTargets(ctx, tx, guild, command.IDs)
			if err != nil {
				return struct{}{}, err
			}
			if err := lockOperatorGuildApplicationChange(ctx, tx, actor, guild, guildApplicationTargetAccounts(targets), command.Decision == "approve"); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, decideGuildApplications(ctx, tx, guild, targets, command.Decision)
		})
	return emptyResponse(w, err)
}

func (a *API) submitOperatorGuildApplicationBatch(w http.ResponseWriter, r *http.Request, actor Identity) error {
	guild := r.PathValue("guild")
	var input struct {
		Accounts []string `json:"account_ids"`
		Reason   string   `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if !ValidKey(guild, 64) {
		return ErrInvalid
	}
	accounts, err := normalizeGuildApplicationBatchIDs(input.Accounts)
	if err != nil {
		return err
	}
	audit := struct {
		Accounts []string `json:"account_ids"`
	}{accounts}
	ctx := r.Context()
	result, err := recordOperatorChange(ctx, a.store, actor, operatorGuildWrite, r.Header.Get("Idempotency-Key"),
		"submit_guild_applications", guild, input.Reason, audit, func(tx *sql.Tx) (guildApplicationSubmissionBatch, error) {
			if err := lockOperatorGuildApplicationChange(ctx, tx, actor, guild, accounts, true); err != nil {
				return guildApplicationSubmissionBatch{}, err
			}
			result := guildApplicationSubmissionBatch{Applications: make([]GuildApplication, 0, len(accounts))}
			for _, account := range accounts {
				item, err := submitGuildApplication(ctx, tx, guild, account)
				if err != nil {
					return guildApplicationSubmissionBatch{}, err
				}
				result.Applications = append(result.Applications, item)
			}
			return result, nil
		})
	return Respond(w, result, err)
}
