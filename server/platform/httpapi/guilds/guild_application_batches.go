package guilds

import (
	"context"
	"database/sql"
	"net/http"
	"slices"

	guildapp "github.com/kiroeko/astra-wanderer/server/platform/application/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type ApplicationSubmissionBatch struct {
	Applications []guilds.Application `json:"applications"`
}

func (a endpoints) reviewGuildApplicationBatch(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	guild := r.PathValue("guild")
	if !keys.Valid(guild, 64) {
		return guilds.ErrInvalid
	}
	var command guilds.ApplicationDecisionBatch
	if err := httpjson.Read(w, r, &command); err != nil {
		return err
	}
	target := GuildTargetHookInput{guild}
	input := GuildApplicationBatchReviewHookInput{target, command.IDs, command.Decision}
	err := a.ops.ReviewApplications.Invoke(r.Context(), actor, input,
		func(ctx context.Context, projected GuildApplicationBatchReviewHookInput) error {
			if projected.GuildTargetHookInput != target || !slices.Equal(projected.IDs, command.IDs) {
				return guilds.ErrInvalid
			}
			return a.store.ReviewApplications(ctx, actor.ID, guild, guilds.ApplicationDecisionBatch{IDs: command.IDs, Decision: projected.Decision})
		})
	return httpjson.NoContent(w, err)
}

func (a endpoints) decideOperatorGuildApplicationBatch(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	guild := r.PathValue("guild")
	var input struct {
		guilds.ApplicationDecisionBatch
		Reason string `json:"reason"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	if !keys.Valid(guild, 64) {
		return guilds.ErrInvalid
	}
	command := input.ApplicationDecisionBatch
	if err := command.Normalize(); err != nil {
		return err
	}
	ctx := r.Context()
	_, err := guildapp.RecordApplicationChange(ctx, a.commands, actor, "decide_guild_applications", guild, r.Header.Get("Idempotency-Key"), input.Reason, command, func(tx *sql.Tx) (struct{}, error) {
		targets, err := guilds.ApplicationTargets(ctx, tx, guild, command.IDs)
		if err != nil {
			return struct{}{}, err
		}
		if err := guildapp.LockApplicationChange(ctx, tx, actor, guild, guilds.TargetAccounts(targets), command.Decision == "approve"); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, a.store.DecideApplicationsTx(ctx, tx, guild, targets, command.Decision)
	})
	return httpjson.NoContent(w, err)
}

func (a endpoints) submitOperatorGuildApplicationBatch(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	guild := r.PathValue("guild")
	var input struct {
		Accounts []string `json:"account_ids"`
		Reason   string   `json:"reason"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	if !keys.Valid(guild, 64) {
		return guilds.ErrInvalid
	}
	accounts, err := guilds.NormalizeBatchIDs(input.Accounts)
	if err != nil {
		return err
	}
	audit := struct {
		Accounts []string `json:"account_ids"`
	}{accounts}
	ctx := r.Context()
	result, err := guildapp.RecordApplicationChange(ctx, a.commands, actor, "submit_guild_applications", guild, r.Header.Get("Idempotency-Key"), input.Reason, audit, func(tx *sql.Tx) (ApplicationSubmissionBatch, error) {
		if err := guildapp.LockApplicationChange(ctx, tx, actor, guild, accounts, true); err != nil {
			return ApplicationSubmissionBatch{}, err
		}
		result := ApplicationSubmissionBatch{Applications: make([]guilds.Application, 0, len(accounts))}
		for _, account := range accounts {
			item, err := a.store.SubmitApplicationTx(ctx, tx, guild, account)
			if err != nil {
				return ApplicationSubmissionBatch{}, err
			}
			result.Applications = append(result.Applications, item)
		}
		return result, nil
	})
	return httpjson.OK(w, result, err)
}
