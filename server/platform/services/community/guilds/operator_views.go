package guilds

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

type OperatorGuild struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Owner       string          `json:"owner_id"`
	Open        bool            `json:"open"`
	Size        int             `json:"size"`
	Description string          `json:"description"`
	Language    string          `json:"language"`
	AvatarURL   string          `json:"avatar_url"`
	Metadata    json.RawMessage `json:"metadata"`
	MaxMembers  int             `json:"max_members"`
	Revision    string          `json:"revision"`
	CreatedAt   time.Time       `json:"created_at"`
}

type OperatorDirectory struct {
	Guilds     []OperatorGuild `json:"guilds"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

type OperatorRoster struct {
	Guild      OperatorGuild  `json:"guild"`
	Members    []RosterMember `json:"members"`
	NextCursor string         `json:"next_cursor,omitempty"`
}

type AccountGuild struct {
	Guild  *OperatorGuild `json:"guild"`
	Member *RosterMember  `json:"member"`
}

const operatorGuildView = `SELECT g.id, g.name, g.owner_id, g.open_join,
	(SELECT COUNT(*) FROM guild_members m WHERE m.guild_id = g.id),
	g.description, g.language, g.avatar_url, g.metadata, g.max_members, g.revision::text, g.created_at FROM guilds g`

func scanOperatorGuild(row rowScanner) (OperatorGuild, error) {
	var guild OperatorGuild
	err := row.Scan(&guild.ID, &guild.Name, &guild.Owner, &guild.Open, &guild.Size, &guild.Description,
		&guild.Language, &guild.AvatarURL, &guild.Metadata, &guild.MaxMembers, &guild.Revision, &guild.CreatedAt)
	if isMissing(err) {
		return OperatorGuild{}, ErrNotFound
	}
	return guild, err
}

func (s Repository) OperatorList(ctx context.Context, search, after string, limit int) (OperatorDirectory, error) {
	if limit < 1 || limit > 100 || (after != "" && !keys.Valid(after, 64)) {
		return OperatorDirectory{}, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, operatorGuildView+` WHERE g.id > $1 AND ($2::text = '' OR g.id = $2
		OR strpos(lower(g.name COLLATE "und-x-icu"), lower($2 COLLATE "und-x-icu")) > 0)
		ORDER BY g.id LIMIT $3`, after, search, limit+1)
	if err != nil {
		return OperatorDirectory{}, err
	}
	defer rows.Close()
	page := OperatorDirectory{Guilds: make([]OperatorGuild, 0, limit)}
	for rows.Next() {
		if len(page.Guilds) == limit {
			page.NextCursor = keys.EncodeCursor("guilds:"+search, page.Guilds[limit-1].ID)
			break
		}
		guild, err := scanOperatorGuild(rows)
		if err != nil {
			return OperatorDirectory{}, err
		}
		page.Guilds = append(page.Guilds, guild)
	}
	return page, rows.Err()
}

func ReadOperator(ctx context.Context, db rowQuery, id string) (OperatorGuild, error) {
	return scanOperatorGuild(db.QueryRowContext(ctx, operatorGuildView+` WHERE g.id = $1`, id))
}

func (s Repository) OperatorMembers(ctx context.Context, id, role, after string, limit int) (OperatorRoster, error) {
	if limit < 0 || limit > 100 || !ValidRosterRole(role) || (after != "" && !keys.Valid(after, 64)) {
		return OperatorRoster{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return OperatorRoster{}, err
	}
	defer tx.Rollback()
	guild, err := ReadOperator(ctx, tx, id)
	if err != nil {
		return OperatorRoster{}, err
	}
	fetch := limit + 1
	if limit == 0 {
		// Export uses the complete roster from the same snapshot as the summary.
		fetch = guild.Size
	}
	members, err := readGuildRoster(ctx, tx, id, role, after, fetch)
	if err != nil {
		return OperatorRoster{}, err
	}
	page := OperatorRoster{Guild: guild, Members: members}
	if limit > 0 && len(members) > limit {
		page.NextCursor = keys.EncodeCursor(RosterScope("guild-members:", id, role), members[limit-1].Account)
		page.Members = members[:limit]
	}
	return page, tx.Commit()
}

func (s Repository) OperatorAccountGuild(ctx context.Context, account string) (AccountGuild, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return AccountGuild{}, err
	}
	defer tx.Rollback()
	var member RosterMember
	var guildID, role sql.NullString
	var joinedAt sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT a.id, a.display_name, m.guild_id, m.member_role, m.joined_at
		FROM accounts a LEFT JOIN guild_members m ON m.account_id = a.id WHERE a.id = $1`, account).
		Scan(&member.Account, &member.Name, &guildID, &role, &joinedAt)
	if isMissing(err) {
		return AccountGuild{}, ErrNotFound
	}
	if err != nil {
		return AccountGuild{}, err
	}
	if !guildID.Valid {
		return AccountGuild{}, tx.Commit()
	}
	guild, err := ReadOperator(ctx, tx, guildID.String)
	if err != nil {
		return AccountGuild{}, err
	}
	member.Role, member.JoinedAt = role.String, joinedAt.Time
	return AccountGuild{Guild: &guild, Member: &member}, tx.Commit()
}
