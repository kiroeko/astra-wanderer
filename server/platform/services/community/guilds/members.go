package guilds

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

type MemberAction string

const (
	Kick    MemberAction = "kick"
	Promote MemberAction = "promote"
	Demote  MemberAction = "demote"
)

type MemberPage struct {
	Members    []Member `json:"members"`
	NextCursor string   `json:"next_cursor,omitempty"`
}

// guildRosterMember also carries the join time used by the operator view.
type RosterMember struct {
	Member
	JoinedAt time.Time `json:"joined_at"`
}

func ValidRosterRole(role string) bool {
	return role == "" || role == "owner" || role == "officer" || role == "member"
}

func RosterScope(prefix, guild, role string) string {
	if role == "" {
		return prefix + guild
	}
	return prefix + guild + ":" + role
}

func readGuildRoster(ctx context.Context, tx *sql.Tx, guild, role, after string, limit int) ([]RosterMember, error) {
	rows, err := tx.QueryContext(ctx, `SELECT m.account_id, a.display_name, m.member_role, m.joined_at
		FROM guild_members m JOIN accounts a ON a.id = m.account_id
		WHERE m.guild_id = $1 AND m.account_id > $2 AND ($3 = '' OR m.member_role = $3)
		ORDER BY m.account_id LIMIT $4`, guild, after, role, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := make([]RosterMember, 0, limit)
	for rows.Next() {
		var member RosterMember
		if err := rows.Scan(&member.Account, &member.Name, &member.Role, &member.JoinedAt); err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	return members, rows.Err()
}

// GuildMembers reads the live roster as a current member. The optional role is
// owner, officer, or member; the cursor belongs to that guild and role filter.
func (s Repository) Members(ctx context.Context, guild, viewer, role, cursor string, limit int) (MemberPage, error) {
	if !keys.Valid(guild, 64) || !keys.Valid(viewer, 64) || !ValidRosterRole(role) || limit < 1 || limit > 100 {
		return MemberPage{}, ErrInvalid
	}
	scope := RosterScope("player-guild-members:", guild, role)
	after, err := parseCursor(scope, cursor)
	if err != nil {
		return MemberPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return MemberPage{}, err
	}
	defer tx.Rollback()
	if _, err := Role(ctx, tx, guild, viewer); err != nil {
		return MemberPage{}, err
	}
	rows, err := readGuildRoster(ctx, tx, guild, role, after, limit+1)
	if err != nil {
		return MemberPage{}, err
	}
	page := MemberPage{}
	if len(rows) > limit {
		page.NextCursor = keys.EncodeCursor(scope, rows[limit-1].Account)
		rows = rows[:limit]
	}
	page.Members = make([]Member, 0, len(rows))
	for _, row := range rows {
		page.Members = append(page.Members, row.Member)
	}
	return page, tx.Commit()
}

// ChangeGuildMembers lets the guild owner remove members or set their role
// together. A batch always targets current non-owner members of this guild.
func (s Repository) ChangeMembers(ctx context.Context, guild, actor string, accounts []string, action MemberAction) error {
	if !keys.Valid(guild, 64) || !keys.Valid(actor, 64) || len(accounts) < 1 || len(accounts) > MaxMembers {
		return ErrInvalid
	}
	for _, account := range accounts {
		if !keys.Valid(account, 64) {
			return ErrInvalid
		}
	}
	var role string
	switch action {
	case Kick:
	case Promote:
		role = "officer"
	case Demote:
		role = "member"
	default:
		return ErrInvalid
	}
	targets := slices.Clone(accounts)
	slices.Sort(targets)
	return s.changeGuildMembership(ctx, guild, actor, slices.Compact(targets), role, false)
}

func (s Repository) changeGuildMembership(ctx context.Context, guild, actor string, targets []string, role string, selfLeaving bool) error {
	_, err := inTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if _, err := LockTx(ctx, tx, guild); err != nil {
			return struct{}{}, err
		}
		actorRole, err := Role(ctx, tx, guild, actor)
		if err != nil {
			return struct{}{}, err
		}
		if actorRole != "owner" && !selfLeaving {
			return struct{}{}, ErrForbidden
		}
		// Joins, bans, transfers and account removal take the same guild lock.
		// Changes below only use the membership rows and the existing live topic.
		var editable int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM guild_members
			WHERE guild_id = $1 AND account_id = ANY($2::varchar[]) AND member_role <> 'owner'`,
			guild, targets).Scan(&editable); err != nil {
			return struct{}{}, err
		}
		if editable != len(targets) {
			return struct{}{}, ErrForbidden
		}
		if role == "" {
			_, err = tx.ExecContext(ctx, `DELETE FROM guild_members WHERE guild_id = $1 AND account_id = ANY($2::varchar[])`, guild, targets)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE guild_members SET member_role = $3
				WHERE guild_id = $1 AND account_id = ANY($2::varchar[])`, guild, targets, role)
		}
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, s.markMembershipChanged(ctx, tx, guild)
	})
	return err
}
