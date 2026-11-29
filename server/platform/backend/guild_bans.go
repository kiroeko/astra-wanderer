package backend

import (
	"context"
	"database/sql"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func (a *API) registerGuildBanRoutes() {
	const path = "/v1/guilds/{guild}/bans"
	a.Protect("GET "+path, a.listGuildBans)
	a.Protect("POST "+path, a.banGuildMembers)
	a.Protect("DELETE "+path+"/{account}", a.unbanGuildMember)
}

func (a *API) registerOperatorGuildBanRoutes() {
	const path = "/v1/admin/guilds/{guild}/bans"
	a.operator("GET "+path, "guilds.read", a.listGuildBans)
	a.operator("POST "+path, operatorGuildWrite, a.banGuildMembers)
	a.operator("DELETE "+path+"/{account}", operatorGuildWrite, a.unbanGuildMember)
}

func (a *API) listGuildBans(w http.ResponseWriter, r *http.Request, actor Identity) error {
	guild := r.PathValue("guild")
	if !ValidKey(guild, 64) {
		return ErrInvalid
	}
	query, limit, err := keysetPageQuery(r)
	if err != nil {
		return err
	}
	if actor.Scope == "operator" {
		page, err := a.store.Guilds.Bans(r.Context(), guild, actor.ID, true, query.Get("after"), limit)
		return Respond(w, page, err)
	}
	target := GuildTargetHookInput{guild}
	page, err := runGameREST(a, r, actor, "guilds.bans", GuildPageHookInput{target, PageHookInput{query.Get("after"), limit}},
		func(ctx context.Context, projected GuildPageHookInput) (guilds.BanPage, error) {
			if projected.GuildTargetHookInput != target {
				return guilds.BanPage{}, ErrInvalid
			}
			return a.store.Guilds.Bans(ctx, guild, actor.ID, false, projected.Cursor, projected.Limit)
		})
	return Respond(w, page, err)
}

func (a *API) banGuildMembers(w http.ResponseWriter, r *http.Request, actor Identity) error {
	guild := r.PathValue("guild")
	var input struct {
		guilds.BanInput
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if !ValidKey(guild, 64) || len(input.AccountIDs) == 0 || len(input.AccountIDs) > guilds.MaxMembers ||
		input.DurationSeconds < 0 || input.DurationSeconds > guilds.MaxBanSeconds ||
		(actor.Scope != "operator" && input.Reason != "") {
		return ErrInvalid
	}
	for _, account := range input.AccountIDs {
		if !ValidKey(account, 64) {
			return ErrInvalid
		}
	}
	slices.Sort(input.AccountIDs)
	input.AccountIDs = slices.Compact(input.AccountIDs)
	apply := func(ctx context.Context, duration int) error {
		ban := guilds.BanInput{AccountIDs: input.AccountIDs, DurationSeconds: duration}
		return a.changeGuildBan(r.WithContext(ctx), actor, guild, "ban_guild_members", input.Reason, ban.AccountIDs, ban,
			func(tx *sql.Tx, issuer string) error {
				return a.store.Guilds.ApplyBansTx(ctx, tx, guild, actor.ID, issuer, ban)
			})
	}
	if actor.Scope == "operator" {
		return emptyResponse(w, apply(r.Context(), input.DurationSeconds))
	}
	operation := GuildBanHookInput{GuildTargetHookInput{guild}, input.AccountIDs, input.DurationSeconds}
	err := runGameRESTEmpty(a, r, actor, "guilds.ban", operation, func(ctx context.Context, projected GuildBanHookInput) error {
		if projected.GuildID != guild || !slices.Equal(projected.AccountIDs, input.AccountIDs) ||
			projected.DurationSeconds < 0 || projected.DurationSeconds > guilds.MaxBanSeconds {
			return ErrInvalid
		}
		return apply(ctx, projected.DurationSeconds)
	})
	return emptyResponse(w, err)
}

func (a *API) unbanGuildMember(w http.ResponseWriter, r *http.Request, actor Identity) error {
	guild, account := r.PathValue("guild"), r.PathValue("account")
	if !ValidKey(guild, 64) || !ValidKey(account, 64) {
		return ErrInvalid
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if actor.Scope == "operator" {
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
	}
	audit := struct {
		Account string `json:"account_id"`
	}{account}
	remove := func(ctx context.Context) error {
		return a.changeGuildBan(r.WithContext(ctx), actor, guild, "unban_guild_member", input.Reason, nil, audit,
			func(tx *sql.Tx, issuer string) error {
				return guilds.UnbanTx(ctx, tx, guild, account, issuer)
			})
	}
	if actor.Scope == "operator" {
		return emptyResponse(w, remove(r.Context()))
	}
	target := GuildMemberHookInput{GuildTargetHookInput{guild}, account}
	err := runGameRESTEmpty(a, r, actor, "guilds.unban", target, func(ctx context.Context, projected GuildMemberHookInput) error {
		if projected != target {
			return ErrInvalid
		}
		return remove(ctx)
	})
	return emptyResponse(w, err)
}

func (a *API) changeGuildBan(r *http.Request, actor Identity, guild, action, reason string, accounts []string, audit any,
	mutation func(*sql.Tx, string) error) error {
	// Include the actor in the same order because an operator's audit row
	// references the account. Do not acquire new account locks after the guild.
	ids := slices.Concat(accounts, []string{actor.ID})
	slices.Sort(ids)
	ids = slices.Compact(ids)
	ctx := r.Context()
	change := func(tx *sql.Tx) (struct{}, error) {
		if err := lockAccounts(ctx, tx, ids...); err != nil {
			return struct{}{}, err
		}
		if actor.Scope == "operator" {
			if err := requireOperatorPermissions(ctx, tx, actor, operatorGuildWrite); err != nil {
				return struct{}{}, err
			}
		}
		if _, err := guilds.LockTx(ctx, tx, guild); err != nil {
			return struct{}{}, err
		}
		issuer, err := guilds.BanIssuer(ctx, tx, guild, actor.ID, actor.Scope == "operator")
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, mutation(tx, issuer)
	}
	if actor.Scope == "operator" {
		_, err := recordOperatorChange(ctx, a.store, actor, operatorGuildWrite, r.Header.Get("Idempotency-Key"),
			action, guild, reason, audit, change)
		return err
	}
	_, err := InTx(ctx, a.store, change)
	return err
}
