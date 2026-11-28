package backend

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"time"
)

type GuildMemberAction string

const (
	GuildKick    GuildMemberAction = "kick"
	GuildPromote GuildMemberAction = "promote"
	GuildDemote  GuildMemberAction = "demote"
)

type GuildMemberPage struct {
	Members    []GuildMember `json:"members"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

// guildRosterMember also carries the join time used by the operator view.
type guildRosterMember struct {
	GuildMember
	JoinedAt time.Time `json:"joined_at"`
}

func validGuildRosterRole(role string) bool {
	return role == "" || role == "owner" || role == "officer" || role == "member"
}

func guildRosterScope(prefix, guild, role string) string {
	if role == "" {
		return prefix + guild
	}
	return prefix + guild + ":" + role
}

func readGuildRoster(ctx context.Context, tx *sql.Tx, guild, role, after string, limit int) ([]guildRosterMember, error) {
	rows, err := tx.QueryContext(ctx, `SELECT m.account_id, a.display_name, m.member_role, m.joined_at
		FROM guild_members m JOIN accounts a ON a.id = m.account_id
		WHERE m.guild_id = $1 AND m.account_id > $2 AND ($3 = '' OR m.member_role = $3)
		ORDER BY m.account_id LIMIT $4`, guild, after, role, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := make([]guildRosterMember, 0, limit)
	for rows.Next() {
		var member guildRosterMember
		if err := rows.Scan(&member.Account, &member.Name, &member.Role, &member.JoinedAt); err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	return members, rows.Err()
}

// GuildMembers reads the live roster as a current member. The optional role is
// owner, officer, or member; the cursor belongs to that guild and role filter.
func (s *Store) GuildMembers(ctx context.Context, guild, viewer, role, cursor string, limit int) (GuildMemberPage, error) {
	if !ValidKey(guild, 64) || !ValidKey(viewer, 64) || !validGuildRosterRole(role) || limit < 1 || limit > 100 {
		return GuildMemberPage{}, ErrInvalid
	}
	scope := guildRosterScope("player-guild-members:", guild, role)
	after, err := parseKeysetCursor(scope, cursor)
	if err != nil {
		return GuildMemberPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return GuildMemberPage{}, err
	}
	defer tx.Rollback()
	if _, err := guildRole(ctx, tx, guild, viewer); err != nil {
		return GuildMemberPage{}, err
	}
	rows, err := readGuildRoster(ctx, tx, guild, role, after, limit+1)
	if err != nil {
		return GuildMemberPage{}, err
	}
	page := GuildMemberPage{}
	if len(rows) > limit {
		page.NextCursor = keysetCursor(scope, rows[limit-1].Account)
		rows = rows[:limit]
	}
	page.Members = make([]GuildMember, 0, len(rows))
	for _, row := range rows {
		page.Members = append(page.Members, row.GuildMember)
	}
	return page, tx.Commit()
}

// ChangeGuildMembers lets the guild owner remove members or set their role
// together. A batch always targets current non-owner members of this guild.
func (s *Store) ChangeGuildMembers(ctx context.Context, guild, actor string, accounts []string, action GuildMemberAction) error {
	if !ValidKey(guild, 64) || !ValidKey(actor, 64) || len(accounts) < 1 || len(accounts) > maxGuildMembers {
		return ErrInvalid
	}
	for _, account := range accounts {
		if !ValidKey(account, 64) {
			return ErrInvalid
		}
	}
	var role string
	switch action {
	case GuildKick:
	case GuildPromote:
		role = "officer"
	case GuildDemote:
		role = "member"
	default:
		return ErrInvalid
	}
	targets := slices.Clone(accounts)
	slices.Sort(targets)
	return s.changeGuildMembership(ctx, guild, actor, slices.Compact(targets), role, false)
}

func (s *Store) changeGuildMembership(ctx context.Context, guild, actor string, targets []string, role string, selfLeaving bool) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if _, err := lockGuild(ctx, tx, guild); err != nil {
			return struct{}{}, err
		}
		actorRole, err := guildRole(ctx, tx, guild, actor)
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
		return struct{}{}, markGuildMembershipChanged(ctx, tx, guild)
	})
	return err
}

func (a *API) readPlayerGuildMembers(w http.ResponseWriter, r *http.Request, actor Identity) error {
	query, limit, err := keysetPageQuery(r, "role")
	if err != nil {
		return err
	}
	input := GuildRosterHookInput{GuildTargetHookInput{r.PathValue("guild")}, PageHookInput{query.Get("after"), limit}, query.Get("role")}
	page, err := runGameREST(a, r, actor, "guilds.members", input,
		func(ctx context.Context, projected GuildRosterHookInput) (GuildMemberPage, error) {
			if projected.GuildTargetHookInput != input.GuildTargetHookInput || projected.Role != input.Role {
				return GuildMemberPage{}, ErrInvalid
			}
			return a.store.GuildMembers(ctx, input.GuildID, actor.ID, input.Role, projected.Cursor, projected.Limit)
		})
	return Respond(w, page, err)
}

func (a *API) changePlayerGuildMembers(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var body struct {
		AccountIDs []string          `json:"account_ids"`
		Action     GuildMemberAction `json:"action"`
	}
	if err := ReadJSON(w, r, &body); err != nil {
		return err
	}
	input := GuildMemberBatchHookInput{GuildTargetHookInput{r.PathValue("guild")}, body.AccountIDs, body.Action}
	return emptyResponse(w, runGameRESTEmpty(a, r, actor, "guilds.change_members", input,
		func(ctx context.Context, projected GuildMemberBatchHookInput) error {
			if projected.GuildTargetHookInput != input.GuildTargetHookInput || !slices.Equal(projected.AccountIDs, input.AccountIDs) ||
				projected.Action != input.Action {
				return ErrInvalid
			}
			return a.store.ChangeGuildMembers(ctx, input.GuildID, actor.ID, input.AccountIDs, input.Action)
		}))
}
