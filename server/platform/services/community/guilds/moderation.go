package guilds

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

type AddMembersReceipt struct {
	Added    int64  `json:"added"`
	Revision string `json:"revision"`
}

type LockedState struct {
	Name       string
	Owner      string
	MaxMembers int
	Revision   int64
}

func LockStateTx(ctx context.Context, tx *sql.Tx, guild string, revision int64) (LockedState, error) {
	var state LockedState
	err := tx.QueryRowContext(ctx, `SELECT name, owner_id, max_members, revision FROM guilds WHERE id = $1 FOR UPDATE`, guild).
		Scan(&state.Name, &state.Owner, &state.MaxMembers, &state.Revision)
	if isMissing(err) {
		return state, ErrNotFound
	}
	if err == nil && state.Revision != revision {
		return state, ErrConflict
	}
	return state, err
}

func (s Repository) AddMembersTx(ctx context.Context, tx *sql.Tx, guild string, state LockedState,
	accounts []string) (AddMembersReceipt, error) {
	var empty AddMembersReceipt
	var size, existing int
	var elsewhere, guildBanned bool
	if err := tx.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM guild_members WHERE guild_id = $1),
		COUNT(*) FILTER (WHERE guild_id = $1), COALESCE(BOOL_OR(guild_id <> $1), FALSE),
		EXISTS (SELECT 1 FROM guild_bans WHERE guild_id = $1 AND account_id = ANY($2::varchar[])
			AND (expires_at IS NULL OR expires_at > statement_timestamp()))
		FROM guild_members WHERE account_id = ANY($2::varchar[])`, guild, accounts).Scan(&size, &existing, &elsewhere, &guildBanned); err != nil {
		return empty, err
	}
	if guildBanned {
		return empty, ErrForbidden
	}
	if elsewhere || size+len(accounts)-existing > state.MaxMembers {
		return empty, ErrConflict
	}
	rows, err := tx.QueryContext(ctx, `INSERT INTO guild_members (guild_id, account_id, member_role)
		SELECT $1, requested.id, 'member' FROM unnest($2::varchar[]) AS requested(id)
		WHERE NOT EXISTS (SELECT 1 FROM guild_members WHERE account_id = requested.id)
		RETURNING account_id`, guild, accounts)
	if err != nil {
		return empty, duplicateRecord(err)
	}
	defer rows.Close()
	var added []string
	for rows.Next() {
		var account string
		if err := rows.Scan(&account); err != nil {
			return empty, err
		}
		added = append(added, account)
	}
	err = rows.Err()
	if err != nil {
		return empty, duplicateRecord(err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM guild_invites WHERE guild_id = $1 AND account_id = ANY($2::varchar[])`, guild, accounts); err != nil {
		return empty, err
	}
	if len(added) != 0 {
		if err := s.markMembershipChanged(ctx, tx, guild); err != nil {
			return empty, err
		}
		state.Revision++
		event := "guild-join/" + guild + "/" + strconv.FormatInt(state.Revision, 10)
		for _, account := range added {
			if err := resolveGuildApplicationsOnAdmission(ctx, tx, guild, account); err != nil {
				return empty, err
			}
			if err := s.notify(ctx, tx, account, event, "guild_joined", map[string]string{"guild_id": guild, "name": state.Name}); err != nil {
				return empty, err
			}
		}
	}
	return AddMembersReceipt{Added: int64(len(added)), Revision: strconv.FormatInt(state.Revision, 10)}, nil
}

func (s Repository) ChangeMemberTx(ctx context.Context, tx *sql.Tx, guild, owner, account, role string) error {
	if account == owner {
		return ErrConflict
	}
	currentRole, err := Role(ctx, tx, guild, account)
	if errors.Is(err, ErrForbidden) {
		return ErrNotFound
	}
	if err != nil || role == currentRole {
		return err
	}
	if role == "" {
		_, err = tx.ExecContext(ctx, `DELETE FROM guild_members WHERE guild_id = $1 AND account_id = $2`, guild, account)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE guild_members SET member_role = $3 WHERE guild_id = $1 AND account_id = $2`, guild, account, role)
	}
	if err != nil {
		return err
	}
	return s.markMembershipChanged(ctx, tx, guild)
}

func (s Repository) TransferTx(ctx context.Context, tx *sql.Tx, guild, owner, successor string) error {
	if successor == owner {
		return nil
	}
	if _, err := Role(ctx, tx, guild, successor); err != nil {
		if errors.Is(err, ErrForbidden) {
			return ErrNotFound
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE guild_members SET member_role = 'officer' WHERE guild_id = $1 AND account_id = $2`, guild, owner); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE guild_members SET member_role = 'owner' WHERE guild_id = $1 AND account_id = $2`, guild, successor); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE guilds SET owner_id = $2 WHERE id = $1`, guild, successor); err != nil {
		return err
	}
	return s.markMembershipChanged(ctx, tx, guild)
}
