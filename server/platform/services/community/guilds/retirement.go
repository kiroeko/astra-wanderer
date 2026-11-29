package guilds

import (
	"context"
	"database/sql"
)

func (s Repository) RetireAccountTx(ctx context.Context, tx *sql.Tx, account string) error {
	var guild, owner string
	err := tx.QueryRowContext(ctx, `SELECT g.id, g.owner_id FROM guilds g JOIN guild_members m ON m.guild_id = g.id
		WHERE m.account_id = $1 FOR UPDATE OF g`, account).Scan(&guild, &owner)
	if err != nil && !isMissing(err) {
		return err
	}
	if guild != "" {
		if err := s.removeAccountMember(ctx, tx, guild, owner, account); err != nil {
			return err
		}
	}
	for _, step := range []string{
		`DELETE FROM guild_invites WHERE account_id = $1`,
		`DELETE FROM guild_applications WHERE account_id = $1`,
		`DELETE FROM guild_bans WHERE account_id = $1`,
	} {
		if _, err := tx.ExecContext(ctx, step, account); err != nil {
			return err
		}
	}
	return nil
}

func (s Repository) removeAccountMember(ctx context.Context, tx *sql.Tx, guild, owner, account string) error {
	if owner == account {
		var successor string
		err := tx.QueryRowContext(ctx, `SELECT account_id FROM guild_members WHERE guild_id = $1 AND account_id <> $2
			ORDER BY (member_role = 'officer') DESC, joined_at, account_id LIMIT 1`, guild, account).Scan(&successor)
		if isMissing(err) {
			return s.DeleteTx(ctx, tx, guild)
		}
		if err != nil {
			return err
		}
		if err := s.TransferTx(ctx, tx, guild, owner, successor); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM guild_members WHERE guild_id = $1 AND account_id = $2`, guild, account); err != nil {
		return err
	}
	if owner == account {
		// The transfer already published the guild revision in this transaction.
		return nil
	}
	return s.markMembershipChanged(ctx, tx, guild)
}
