package guilds

import (
	"context"
	"crypto/rand"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

const MaxBanSeconds = 365 * 24 * 60 * 60

type Ban struct {
	AccountID   string     `json:"account_id"`
	DisplayName string     `json:"display_name"`
	BannedAt    time.Time  `json:"banned_at"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
}

type BanPage struct {
	Bans       []Ban  `json:"bans"`
	NextCursor string `json:"next_cursor,omitempty"`
}

type BanInput struct {
	AccountIDs      []string `json:"account_ids"`
	DurationSeconds int      `json:"duration_seconds,omitempty"`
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

func BanIssuer(ctx context.Context, db rowQuery, guild, account string, operator bool) (string, error) {
	if operator {
		var id string
		err := db.QueryRowContext(ctx, `SELECT id FROM guilds WHERE id = $1`, guild).Scan(&id)
		if isMissing(err) {
			return "", ErrNotFound
		}
		return "operator", err
	}
	var role string
	err := db.QueryRowContext(ctx, `SELECT m.member_role FROM guild_members m
		JOIN accounts a ON a.id = m.account_id WHERE m.guild_id = $1 AND m.account_id = $2
		AND m.member_role IN ('owner', 'officer')
		AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())`, guild, account).Scan(&role)
	if isMissing(err) {
		return "", ErrForbidden
	}
	return role, err
}

func (s Repository) Bans(ctx context.Context, guild, account string, operator bool, cursor string, limit int) (BanPage, error) {
	if limit < 1 || limit > 100 {
		return BanPage{}, ErrInvalid
	}
	cursorScope := "guild-bans:" + guild
	after, err := parseCursor(cursorScope, cursor)
	if err != nil {
		return BanPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return BanPage{}, err
	}
	defer tx.Rollback()
	if _, err := BanIssuer(ctx, tx, guild, account, operator); err != nil {
		return BanPage{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT b.account_id, a.display_name, b.banned_at, b.expires_at
		FROM guild_bans b JOIN accounts a ON a.id = b.account_id
		WHERE b.guild_id = $1 AND b.account_id > $2 AND (b.expires_at IS NULL OR b.expires_at > statement_timestamp())
		ORDER BY b.account_id LIMIT $3`, guild, after, limit+1)
	if err != nil {
		return BanPage{}, err
	}
	defer rows.Close()
	page := BanPage{Bans: make([]Ban, 0, limit)}
	for rows.Next() {
		if len(page.Bans) == limit {
			page.NextCursor = keys.EncodeCursor(cursorScope, page.Bans[limit-1].AccountID)
			break
		}
		var ban Ban
		if err := rows.Scan(&ban.AccountID, &ban.DisplayName, &ban.BannedAt, &ban.ExpiresAt); err != nil {
			return BanPage{}, err
		}
		page.Bans = append(page.Bans, ban)
	}
	if err := rows.Err(); err != nil {
		return BanPage{}, err
	}
	if err := rows.Close(); err != nil {
		return BanPage{}, err
	}
	return page, tx.Commit()
}

func readActiveGuildBanIssuer(ctx context.Context, tx *sql.Tx, guild, account string) (string, error) {
	var issuer string
	err := tx.QueryRowContext(ctx, `SELECT issuer_kind FROM guild_bans WHERE guild_id = $1 AND account_id = $2
		AND (expires_at IS NULL OR expires_at > statement_timestamp())`, guild, account).Scan(&issuer)
	if isMissing(err) {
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

// ApplyBansTx writes a validated batch while the caller holds the guild lock.
func (s Repository) ApplyBansTx(ctx context.Context, tx *sql.Tx, guild, actor, issuer string, input BanInput) error {
	if len(input.AccountIDs) == 0 || len(input.AccountIDs) > MaxMembers ||
		input.DurationSeconds < 0 || input.DurationSeconds > MaxBanSeconds || guildBanIssuerPriority(issuer) == 0 {
		return ErrInvalid
	}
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
		changed, err := s.applyBan(ctx, tx, guild, guildName, actor, issuer, account, now, expiresAt)
		if err != nil {
			return err
		}
		membershipChanged = membershipChanged || changed
	}
	if membershipChanged {
		return s.markMembershipChanged(ctx, tx, guild)
	}
	return nil
}

func (s Repository) applyBan(ctx context.Context, tx *sql.Tx, guild, guildName, actor, issuer, account string, now time.Time,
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
		if err := s.notify(ctx, tx, account, "guild-ban/"+rand.Text(), "guild_banned", payload); err != nil {
			return false, err
		}
	}
	return removedCount > 0, nil
}

// UnbanTx removes a ban under the guild lock subject to issuer precedence.
func UnbanTx(ctx context.Context, tx *sql.Tx, guild, account, issuer string) error {
	latest, err := readActiveGuildBanIssuer(ctx, tx, guild, account)
	if err != nil {
		return err
	}
	if guildBanIssuerPriority(latest) > guildBanIssuerPriority(issuer) {
		return ErrForbidden
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM guild_bans WHERE guild_id = $1 AND account_id = $2`, guild, account)
	return err
}
