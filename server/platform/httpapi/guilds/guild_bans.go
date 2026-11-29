package guilds

import (
	"context"
	"database/sql"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (a endpoints) registerGuildBanRoutes() {
	const path = "/v1/guilds/{guild}/bans"
	a.player("GET "+path, a.listGuildBans)
	a.player("POST "+path, a.banGuildMembers)
	a.player("DELETE "+path+"/{account}", a.unbanGuildMember)
}

func (a endpoints) registerOperatorGuildBanRoutes() {
	const path = "/v1/admin/guilds/{guild}/bans"
	a.operator("GET "+path, "guilds.read", a.listGuildBans)
	a.operator("POST "+path, operatorGuildWrite, a.banGuildMembers)
	a.operator("DELETE "+path+"/{account}", operatorGuildWrite, a.unbanGuildMember)
}

func (a endpoints) listGuildBans(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	guild := r.PathValue("guild")
	if !keys.Valid(guild, 64) {
		return guilds.ErrInvalid
	}
	query, limit, err := httpjson.KeysetPageQuery(r)
	if err != nil {
		return err
	}
	if actor.Scope == "operator" {
		page, err := a.store.Bans(r.Context(), guild, actor.ID, true, query.Get("after"), limit)
		return httpjson.OK(w, page, err)
	}
	target := GuildTargetHookInput{guild}
	page, err := a.ops.Bans.Invoke(r.Context(), actor, GuildPageHookInput{target, PageHookInput{query.Get("after"), limit}},
		func(ctx context.Context, projected GuildPageHookInput) (guilds.BanPage, error) {
			if projected.GuildTargetHookInput != target {
				return guilds.BanPage{}, guilds.ErrInvalid
			}
			return a.store.Bans(ctx, guild, actor.ID, false, projected.Cursor, projected.Limit)
		})
	return httpjson.OK(w, page, err)
}

func (a endpoints) banGuildMembers(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	guild := r.PathValue("guild")
	var input struct {
		guilds.BanInput
		Reason string `json:"reason"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	if !keys.Valid(guild, 64) || len(input.AccountIDs) == 0 || len(input.AccountIDs) > guilds.MaxMembers ||
		input.DurationSeconds < 0 || input.DurationSeconds > guilds.MaxBanSeconds ||
		(actor.Scope != "operator" && input.Reason != "") {
		return guilds.ErrInvalid
	}
	for _, account := range input.AccountIDs {
		if !keys.Valid(account, 64) {
			return guilds.ErrInvalid
		}
	}
	slices.Sort(input.AccountIDs)
	input.AccountIDs = slices.Compact(input.AccountIDs)
	apply := func(ctx context.Context, duration int) error {
		ban := guilds.BanInput{AccountIDs: input.AccountIDs, DurationSeconds: duration}
		return a.commands.ChangeBan(ctx, actor, guild, r.Header.Get("Idempotency-Key"), "ban_guild_members", input.Reason, ban.AccountIDs, ban,
			func(tx *sql.Tx, issuer string) error {
				return a.store.ApplyBansTx(ctx, tx, guild, actor.ID, issuer, ban)
			})
	}
	if actor.Scope == "operator" {
		return httpjson.NoContent(w, apply(r.Context(), input.DurationSeconds))
	}
	operation := GuildBanHookInput{GuildTargetHookInput{guild}, input.AccountIDs, input.DurationSeconds}
	err := a.ops.Ban.Invoke(r.Context(), actor, operation, func(ctx context.Context, projected GuildBanHookInput) error {
		if projected.GuildID != guild || !slices.Equal(projected.AccountIDs, input.AccountIDs) ||
			projected.DurationSeconds < 0 || projected.DurationSeconds > guilds.MaxBanSeconds {
			return guilds.ErrInvalid
		}
		return apply(ctx, projected.DurationSeconds)
	})
	return httpjson.NoContent(w, err)
}

func (a endpoints) unbanGuildMember(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	guild, account := r.PathValue("guild"), r.PathValue("account")
	if !keys.Valid(guild, 64) || !keys.Valid(account, 64) {
		return guilds.ErrInvalid
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if actor.Scope == "operator" {
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
	}
	audit := struct {
		Account string `json:"account_id"`
	}{account}
	remove := func(ctx context.Context) error {
		return a.commands.ChangeBan(ctx, actor, guild, r.Header.Get("Idempotency-Key"), "unban_guild_member", input.Reason, nil, audit,
			func(tx *sql.Tx, issuer string) error {
				return guilds.UnbanTx(ctx, tx, guild, account, issuer)
			})
	}
	if actor.Scope == "operator" {
		return httpjson.NoContent(w, remove(r.Context()))
	}
	target := GuildMemberHookInput{GuildTargetHookInput{guild}, account}
	err := a.ops.Unban.Invoke(r.Context(), actor, target, func(ctx context.Context, projected GuildMemberHookInput) error {
		if projected != target {
			return guilds.ErrInvalid
		}
		return remove(ctx)
	})
	return httpjson.NoContent(w, err)
}
