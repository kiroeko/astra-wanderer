package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/http"
	"slices"
	"time"
)

const maxGuildBanDurationSeconds = 365 * 24 * 60 * 60

type GuildBan struct {
	AccountID   string     `json:"account_id"`
	DisplayName string     `json:"display_name"`
	BannedAt    time.Time  `json:"banned_at"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
}

type GuildBanPage struct {
	Bans       []GuildBan `json:"bans"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

type guildBanInput struct {
	AccountIDs      []string `json:"account_ids"`
	DurationSeconds int      `json:"duration_seconds,omitempty"`
}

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

func requireGuildAdmissionAllowed(ctx context.Context, db rowQuery, guild, account string) error {
	var blocked bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM guild_bans WHERE guild_id = $1 AND account_id = $2
		AND (expires_at IS NULL OR expires_at > statement_timestamp()))`, guild, account).Scan(&blocked)
	if err == nil && blocked {
		return ErrForbidden
	}
	return err
}

func readGuildBanIssuer(ctx context.Context, db rowQuery, guild string, actor Identity) (string, error) {
	if actor.Scope == "operator" {
		var id string
		err := db.QueryRowContext(ctx, `SELECT id FROM guilds WHERE id = $1`, guild).Scan(&id)
		if IsMissing(err) {
			return "", ErrNotFound
		}
		return "operator", err
	}
	var role string
	err := db.QueryRowContext(ctx, `SELECT m.member_role FROM guild_members m
		JOIN accounts a ON a.id = m.account_id WHERE m.guild_id = $1 AND m.account_id = $2
		AND m.member_role IN ('owner', 'officer')
		AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())`, guild, actor.ID).Scan(&role)
	if IsMissing(err) {
		return "", ErrForbidden
	}
	return role, err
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
		page, err := a.store.readGuildBans(r.Context(), actor, guild, query.Get("after"), limit)
		return Respond(w, page, err)
	}
	target := GuildTargetHookInput{guild}
	page, err := runGameREST(a, r, actor, "guilds.bans", GuildPageHookInput{target, PageHookInput{query.Get("after"), limit}},
		func(ctx context.Context, projected GuildPageHookInput) (GuildBanPage, error) {
			if projected.GuildTargetHookInput != target {
				return GuildBanPage{}, ErrInvalid
			}
			return a.store.readGuildBans(ctx, actor, guild, projected.Cursor, projected.Limit)
		})
	return Respond(w, page, err)
}

func (s *Store) readGuildBans(ctx context.Context, actor Identity, guild, cursor string, limit int) (GuildBanPage, error) {
	if limit < 1 || limit > 100 {
		return GuildBanPage{}, ErrInvalid
	}
	cursorScope := "guild-bans:" + guild
	after, err := parseKeysetCursor(cursorScope, cursor)
	if err != nil {
		return GuildBanPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return GuildBanPage{}, err
	}
	defer tx.Rollback()
	if _, err := readGuildBanIssuer(ctx, tx, guild, actor); err != nil {
		return GuildBanPage{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT b.account_id, a.display_name, b.banned_at, b.expires_at
		FROM guild_bans b JOIN accounts a ON a.id = b.account_id
		WHERE b.guild_id = $1 AND b.account_id > $2 AND (b.expires_at IS NULL OR b.expires_at > statement_timestamp())
		ORDER BY b.account_id LIMIT $3`, guild, after, limit+1)
	if err != nil {
		return GuildBanPage{}, err
	}
	defer rows.Close()
	page := GuildBanPage{Bans: make([]GuildBan, 0, limit)}
	for rows.Next() {
		if len(page.Bans) == limit {
			page.NextCursor = keysetCursor(cursorScope, page.Bans[limit-1].AccountID)
			break
		}
		var ban GuildBan
		if err := rows.Scan(&ban.AccountID, &ban.DisplayName, &ban.BannedAt, &ban.ExpiresAt); err != nil {
			return GuildBanPage{}, err
		}
		page.Bans = append(page.Bans, ban)
	}
	if err := rows.Err(); err != nil {
		return GuildBanPage{}, err
	}
	if err := rows.Close(); err != nil {
		return GuildBanPage{}, err
	}
	return page, tx.Commit()
}

func (a *API) banGuildMembers(w http.ResponseWriter, r *http.Request, actor Identity) error {
	guild := r.PathValue("guild")
	var input struct {
		guildBanInput
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if !ValidKey(guild, 64) || len(input.AccountIDs) == 0 || len(input.AccountIDs) > maxGuildMembers ||
		input.DurationSeconds < 0 || input.DurationSeconds > maxGuildBanDurationSeconds ||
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
		ban := guildBanInput{AccountIDs: input.AccountIDs, DurationSeconds: duration}
		return a.changeGuildBan(r.WithContext(ctx), actor, guild, "ban_guild_members", input.Reason, ban.AccountIDs, ban,
			func(tx *sql.Tx, issuer string) error {
				return applyGuildBans(ctx, tx, guild, actor.ID, issuer, ban)
			})
	}
	if actor.Scope == "operator" {
		return emptyResponse(w, apply(r.Context(), input.DurationSeconds))
	}
	operation := GuildBanHookInput{GuildTargetHookInput{guild}, input.AccountIDs, input.DurationSeconds}
	err := runGameRESTEmpty(a, r, actor, "guilds.ban", operation, func(ctx context.Context, projected GuildBanHookInput) error {
		if projected.GuildID != guild || !slices.Equal(projected.AccountIDs, input.AccountIDs) ||
			projected.DurationSeconds < 0 || projected.DurationSeconds > maxGuildBanDurationSeconds {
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
				latest, err := readActiveGuildBanIssuer(ctx, tx, guild, account)
				if err != nil {
					return err
				}
				if guildBanIssuerPriority(latest) > guildBanIssuerPriority(issuer) {
					return ErrForbidden
				}
				_, err = tx.ExecContext(ctx, `DELETE FROM guild_bans WHERE guild_id = $1 AND account_id = $2`, guild, account)
				return err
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
		if _, err := lockGuild(ctx, tx, guild); err != nil {
			return struct{}{}, err
		}
		issuer, err := readGuildBanIssuer(ctx, tx, guild, actor)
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

func readActiveGuildBanIssuer(ctx context.Context, tx *sql.Tx, guild, account string) (string, error) {
	var issuer string
	err := tx.QueryRowContext(ctx, `SELECT issuer_kind FROM guild_bans WHERE guild_id = $1 AND account_id = $2
		AND (expires_at IS NULL OR expires_at > statement_timestamp())`, guild, account).Scan(&issuer)
	if IsMissing(err) {
		return "", nil
	}
	return issuer, err
}

func guildBanIssuerPriority(issuer string) int {
	switch issuer {
	case "operator":
		return 3
	case "owner":
		return 2
	case "officer":
		return 1
	default:
		return 0
	}
}

func applyGuildBans(ctx context.Context, tx *sql.Tx, guild, actor, issuer string, input guildBanInput) error {
	var now time.Time
	var guildName string
	if err := tx.QueryRowContext(ctx, `SELECT name, statement_timestamp() FROM guilds WHERE id = $1`, guild).
		Scan(&guildName, &now); err != nil {
		return err
	}
	var expiresAt *time.Time
	if input.DurationSeconds > 0 {
		expires := now.Add(time.Duration(input.DurationSeconds) * time.Second)
		expiresAt = &expires
	}
	membershipChanged := false
	for _, account := range input.AccountIDs {
		var role string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((
			SELECT member_role FROM guild_members WHERE guild_id = $1 AND account_id = $2), '')`, guild, account).Scan(&role); err != nil {
			return err
		}
		latest, err := readActiveGuildBanIssuer(ctx, tx, guild, account)
		if err != nil {
			return err
		}
		if role == "owner" || (role == "officer" && issuer == "officer") ||
			guildBanIssuerPriority(latest) > guildBanIssuerPriority(issuer) {
			return ErrForbidden
		}
		changed, err := applyGuildBan(ctx, tx, guild, guildName, actor, issuer, account, now, expiresAt)
		if err != nil {
			return err
		}
		membershipChanged = membershipChanged || changed
	}
	if membershipChanged {
		return markGuildMembershipChanged(ctx, tx, guild)
	}
	return nil
}

func applyGuildBan(ctx context.Context, tx *sql.Tx, guild, guildName, actor, issuer, account string, now time.Time,
	expiresAt *time.Time) (bool, error) {
	record, err := tx.ExecContext(ctx, `INSERT INTO guild_bans (guild_id, account_id, banned_by, banned_at, expires_at, issuer_kind)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (guild_id, account_id) DO UPDATE SET banned_by = EXCLUDED.banned_by, banned_at = EXCLUDED.banned_at,
			expires_at = EXCLUDED.expires_at, issuer_kind = EXCLUDED.issuer_kind
		WHERE guild_bans.issuer_kind <> EXCLUDED.issuer_kind
			OR guild_bans.expires_at <= EXCLUDED.banned_at
			OR (guild_bans.expires_at - guild_bans.banned_at) IS DISTINCT FROM (EXCLUDED.expires_at - EXCLUDED.banned_at)`,
		guild, account, actor, now, expiresAt, issuer)
	if err != nil {
		return false, err
	}
	changed, err := record.RowsAffected()
	if err != nil {
		return false, err
	}
	removed, err := tx.ExecContext(ctx, `DELETE FROM guild_members WHERE guild_id = $1 AND account_id = $2`, guild, account)
	if err != nil {
		return false, err
	}
	removedCount, err := removed.RowsAffected()
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM guild_invites WHERE guild_id = $1 AND account_id = $2`, guild, account); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE guild_applications SET state = 'rejected', decided_at = $3
		WHERE guild_id = $1 AND account_id = $2 AND state = 'pending'`, guild, account, now); err != nil {
		return false, err
	}
	if changed > 0 {
		payload := struct {
			GuildID   string     `json:"guild_id"`
			GuildName string     `json:"guild_name"`
			ExpiresAt *time.Time `json:"expires_at,omitempty"`
		}{guild, guildName, expiresAt}
		if err := notify(ctx, tx, account, "guild-ban/"+rand.Text(), "guild_banned", payload); err != nil {
			return false, err
		}
	}
	return removedCount > 0, nil
}
