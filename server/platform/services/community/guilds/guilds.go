package guilds

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
)

const MaxMembers = 64

type Guild struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Owner       string   `json:"owner_id"`
	Open        bool     `json:"open"`
	Size        int      `json:"size"`
	Description string   `json:"description"`
	Language    string   `json:"language"`
	AvatarURL   string   `json:"avatar_url"`
	MaxMembers  int      `json:"max_members"`
	Revision    string   `json:"revision"`
	Members     []Member `json:"members,omitempty"`
}

type Member struct {
	Account string `json:"account_id"`
	Name    string `json:"display_name"`
	Role    string `json:"role"`
}

func Role(ctx context.Context, db rowQuery, guild, account string) (string, error) {
	var role string
	err := db.QueryRowContext(ctx, `SELECT member_role FROM guild_members WHERE guild_id = $1 AND account_id = $2`, guild, account).Scan(&role)
	if isMissing(err) {
		return "", ErrForbidden
	}
	return role, err
}

func LockTx(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	var open bool
	err := tx.QueryRowContext(ctx, `SELECT open_join FROM guilds WHERE id = $1 FOR UPDATE`, id).Scan(&open)
	if isMissing(err) {
		return false, ErrNotFound
	}
	return open, err
}

const guildView = `SELECT g.id, g.name, g.owner_id, g.open_join, size.members,
	g.description, g.language, g.avatar_url, g.max_members, g.revision::text FROM guilds g
	CROSS JOIN LATERAL (SELECT COUNT(*) AS members FROM guild_members m WHERE m.guild_id = g.id) size`

func scanGuild(row rowScanner) (Guild, error) {
	var guild Guild
	err := row.Scan(&guild.ID, &guild.Name, &guild.Owner, &guild.Open, &guild.Size,
		&guild.Description, &guild.Language, &guild.AvatarURL, &guild.MaxMembers, &guild.Revision)
	if isMissing(err) {
		return Guild{}, ErrNotFound
	}
	return guild, err
}

func (s Repository) Current(ctx context.Context, account string) (*Guild, error) {
	guild, err := scanGuild(s.db.QueryRowContext(ctx, guildView+` JOIN guild_members mine ON mine.guild_id = g.id AND mine.account_id = $1`, account))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT gm.account_id, a.display_name, gm.member_role FROM guild_members gm
		JOIN accounts a ON a.id = gm.account_id WHERE gm.guild_id = $1 AND EXISTS
		(SELECT 1 FROM guild_members mine WHERE mine.guild_id = $2 AND mine.account_id = $3) ORDER BY gm.joined_at, gm.account_id`,
		guild.ID, guild.ID, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var member Member
		if err := rows.Scan(&member.Account, &member.Name, &member.Role); err != nil {
			return nil, err
		}
		guild.Members = append(guild.Members, member)
	}
	return &guild, rows.Err()
}

func (s Repository) Create(ctx context.Context, owner, name string, open bool) (Guild, error) {
	name = strings.TrimSpace(name)
	if !validName(name) {
		return Guild{}, ErrInvalid
	}
	return inTx(ctx, s, func(tx *sql.Tx) (Guild, error) {
		if err := lockAccounts(ctx, tx, owner); err != nil {
			return Guild{}, err
		}
		id := rand.Text()
		if _, err := tx.ExecContext(ctx, `INSERT INTO guilds (id, name, owner_id, open_join) VALUES ($1, $2, $3, $4)`, id, name, owner, open); err != nil {
			return Guild{}, duplicateRecord(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO guild_members (guild_id, account_id, member_role) VALUES ($1, $2, 'owner')`, id, owner); err != nil {
			return Guild{}, duplicateRecord(err)
		}
		if err := resolveGuildApplicationsOnAdmission(ctx, tx, id, owner); err != nil {
			return Guild{}, err
		}
		return scanGuild(tx.QueryRowContext(ctx, guildView+` WHERE g.id = $1`, id))
	})
}

func (s Repository) Join(ctx context.Context, guild, account string) (Guild, error) {
	return inTx(ctx, s, func(tx *sql.Tx) (Guild, error) {
		if err := lockAccounts(ctx, tx, account); err != nil {
			return Guild{}, err
		}
		open, err := LockTx(ctx, tx, guild)
		if err != nil {
			return Guild{}, err
		}
		if _, err := Role(ctx, tx, guild, account); err == nil {
			return scanGuild(tx.QueryRowContext(ctx, guildView+` WHERE g.id = $1`, guild))
		} else if !errors.Is(err, ErrForbidden) {
			return Guild{}, err
		}
		if !open {
			var invited bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM guild_invites WHERE guild_id = $1 AND account_id = $2
				AND expires_at > statement_timestamp())`, guild, account).Scan(&invited); err != nil {
				return Guild{}, err
			}
			if !invited {
				return Guild{}, ErrForbidden
			}
		}
		if err := s.admitMember(ctx, tx, guild, account); err != nil {
			return Guild{}, err
		}
		return scanGuild(tx.QueryRowContext(ctx, guildView+` WHERE g.id = $1`, guild))
	})
}

// admitGuildMember runs under the applicant's account lock and the guild lock.
func (s Repository) admitMember(ctx context.Context, tx *sql.Tx, guild, account string) error {
	if err := requireGuildAdmissionAllowed(ctx, tx, guild, account); err != nil {
		return err
	}
	var allowed bool
	if err := tx.QueryRowContext(ctx, `SELECT banned_until IS NULL OR banned_until <= statement_timestamp()
		FROM accounts WHERE id = $1`, account).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return ErrForbidden
	}
	var size, capacity int
	if err := tx.QueryRowContext(ctx, `SELECT g.max_members, (SELECT COUNT(*) FROM guild_members gm WHERE gm.guild_id = g.id)
		FROM guilds g WHERE g.id = $1`, guild).Scan(&capacity, &size); err != nil {
		return err
	}
	if size >= capacity {
		return ErrConflict
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO guild_members (guild_id, account_id, member_role) VALUES ($1, $2, 'member')`, guild, account); err != nil {
		return duplicateRecord(err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM guild_invites WHERE guild_id = $1 AND account_id = $2`, guild, account); err != nil {
		return err
	}
	if err := resolveGuildApplicationsOnAdmission(ctx, tx, guild, account); err != nil {
		return err
	}
	return s.markMembershipChanged(ctx, tx, guild)
}

func resolveGuildApplicationsOnAdmission(ctx context.Context, tx *sql.Tx, guild, account string) error {
	_, err := tx.ExecContext(ctx, `UPDATE guild_applications
		SET state = CASE WHEN guild_id = $1 THEN 'approved' ELSE 'withdrawn' END, decided_at = statement_timestamp()
		WHERE account_id = $2 AND state = 'pending'`, guild, account)
	return err
}

func (s Repository) Invite(ctx context.Context, guild, from, to string) error {
	if !keys.Valid(to, 64) || from == to {
		return ErrInvalid
	}
	_, err := inTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := lockAccounts(ctx, tx, min(from, to), max(from, to)); err != nil {
			return struct{}{}, err
		}
		if err := relationships.RequireUnblocked(ctx, tx, from, to); err != nil {
			if errors.Is(err, relationships.ErrBlocked) {
				err = ErrForbidden
			}
			return struct{}{}, err
		}
		if _, err := LockTx(ctx, tx, guild); err != nil {
			return struct{}{}, err
		}
		role, err := Role(ctx, tx, guild, from)
		if err != nil {
			return struct{}{}, err
		}
		if role == "member" {
			return struct{}{}, ErrForbidden
		}
		if err := requireGuildAdmissionAllowed(ctx, tx, guild, to); err != nil {
			return struct{}{}, err
		}
		var already bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM guild_members WHERE account_id = $1)`, to).Scan(&already); err != nil {
			return struct{}{}, err
		}
		if already {
			return struct{}{}, ErrConflict
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM guild_invites WHERE guild_id = $1 AND account_id = $2 AND expires_at <= statement_timestamp()`, guild, to); err != nil {
			return struct{}{}, err
		}
		id := rand.Text()
		result, err := tx.ExecContext(ctx, `INSERT INTO guild_invites (guild_id, account_id, expires_at)
			VALUES ($1, $2, statement_timestamp() + INTERVAL '2 day') ON CONFLICT (guild_id, account_id) DO NOTHING`, guild, to)
		if err != nil {
			return struct{}{}, err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 {
			return struct{}{}, err
		}
		return struct{}{}, s.notify(ctx, tx, to, "guild/"+id, "guild_invite", map[string]string{"guild_id": guild, "from": from})
	})
	return err
}

// A role of "" removes the membership. A guild owner can disband it instead.
func (s Repository) EditMember(ctx context.Context, guild, actor, member, role string) error {
	if !keys.Valid(member, 64) || role != "" && role != "member" && role != "officer" {
		return ErrInvalid
	}
	return s.changeGuildMembership(ctx, guild, actor, []string{member}, role, role == "" && actor == member)
}

func (s Repository) markMembershipChanged(ctx context.Context, tx *sql.Tx, guild string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE guilds SET revision = revision + 1 WHERE id = $1`, guild); err != nil {
		return err
	}
	return s.invalidateMembership(ctx, tx, guild)
}

func (s Repository) DeleteTx(ctx context.Context, tx *sql.Tx, guild string) error {
	var deleted string
	err := tx.QueryRowContext(ctx, `DELETE FROM guilds WHERE id = $1 RETURNING id`, guild).Scan(&deleted)
	if isMissing(err) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return s.invalidateMembership(ctx, tx, guild)
}

func (s Repository) DeleteOwned(ctx context.Context, guild, actor string) error {
	_, err := inTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT owner_id FROM guilds WHERE id = $1 FOR UPDATE`, guild).Scan(&owner)
		if isMissing(err) || err == nil && owner != actor {
			return struct{}{}, ErrForbidden
		}
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, s.DeleteTx(ctx, tx, guild)
	})
	return err
}
