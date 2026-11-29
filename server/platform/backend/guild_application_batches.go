package backend

import (
	"context"
	"database/sql"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

type guildApplicationSubmissionBatch struct {
	Applications []guilds.Application `json:"applications"`
}

func (a *API) reviewGuildApplicationBatch(w http.ResponseWriter, r *http.Request, actor Identity) error {
	guild := r.PathValue("guild")
	if !ValidKey(guild, 64) {
		return ErrInvalid
	}
	var command guilds.ApplicationDecisionBatch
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
			return a.store.Guilds.ReviewApplications(ctx, actor.ID, guild, guilds.ApplicationDecisionBatch{IDs: command.IDs, Decision: projected.Decision})
		})
	return emptyResponse(w, err)
}

func (a *API) decideOperatorGuildApplicationBatch(w http.ResponseWriter, r *http.Request, actor Identity) error {
	guild := r.PathValue("guild")
	var input struct {
		guilds.ApplicationDecisionBatch
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if !ValidKey(guild, 64) {
		return ErrInvalid
	}
	command := input.ApplicationDecisionBatch
	if err := command.Normalize(); err != nil {
		return err
	}
	ctx := r.Context()
	_, err := recordOperatorChange(ctx, a.store, actor, operatorGuildWrite, r.Header.Get("Idempotency-Key"),
		"decide_guild_applications", guild, input.Reason, command, func(tx *sql.Tx) (struct{}, error) {
			targets, err := guilds.ApplicationTargets(ctx, tx, guild, command.IDs)
			if err != nil {
				return struct{}{}, err
			}
			if err := lockOperatorGuildApplicationChange(ctx, tx, actor, guild, guilds.TargetAccounts(targets), command.Decision == "approve"); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, a.store.Guilds.DecideApplicationsTx(ctx, tx, guild, targets, command.Decision)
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
	accounts, err := guilds.NormalizeBatchIDs(input.Accounts)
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
			result := guildApplicationSubmissionBatch{Applications: make([]guilds.Application, 0, len(accounts))}
			for _, account := range accounts {
				item, err := a.store.Guilds.SubmitApplicationTx(ctx, tx, guild, account)
				if err != nil {
					return guildApplicationSubmissionBatch{}, err
				}
				result.Applications = append(result.Applications, item)
			}
			return result, nil
		})
	return Respond(w, result, err)
}
