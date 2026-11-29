package guilds

import (
	"context"
	"net/url"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

type DirectoryFilter struct {
	Search, Language string
	Open             *bool
	MinSize, MaxSize int
}

type DirectoryPage struct {
	Guilds     []Guild `json:"guilds"`
	NextCursor string  `json:"next_cursor,omitempty"`
}

func (f DirectoryFilter) Scope() string {
	f = f.withDefaultBounds()
	values := url.Values{"search": {f.Search}, "language": {f.Language},
		"min_size": {strconv.Itoa(f.MinSize)}, "max_size": {strconv.Itoa(f.MaxSize)}}
	if f.Open != nil {
		values.Set("open", strconv.FormatBool(*f.Open))
	}
	return "player-guilds:" + values.Encode()
}

func (f DirectoryFilter) withDefaultBounds() DirectoryFilter {
	if f.MinSize == 0 {
		f.MinSize = 1
	}
	if f.MaxSize == 0 {
		f.MaxSize = MaxMembers
	}
	return f
}

// Directory reads public guilds after the decoded anchor.
func (s Repository) Directory(ctx context.Context, filter DirectoryFilter, after string, limit int) (DirectoryPage, error) {
	filter = filter.withDefaultBounds()
	if limit < 1 || limit > 100 || filter.MinSize < 1 || filter.MaxSize > MaxMembers ||
		filter.MinSize > filter.MaxSize || (after != "" && !keys.Valid(after, 64)) {
		return DirectoryPage{}, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, guildView+` WHERE g.id > $1
		AND ($2::text = '' OR g.id = $2 OR strpos(lower(g.name COLLATE "und-x-icu"), lower($2 COLLATE "und-x-icu")) > 0)
		AND ($3::text = '' OR lower(g.language COLLATE "C") = $3)
		AND ($4::boolean IS NULL OR g.open_join = $4)
		AND size.members BETWEEN $5 AND $6
		ORDER BY g.id LIMIT $7`, after, filter.Search, filter.Language, filter.Open, filter.MinSize, filter.MaxSize, limit+1)
	if err != nil {
		return DirectoryPage{}, err
	}
	defer rows.Close()
	page := DirectoryPage{Guilds: make([]Guild, 0, limit)}
	for rows.Next() {
		if len(page.Guilds) == limit {
			page.NextCursor = keys.EncodeCursor(filter.Scope(), page.Guilds[limit-1].ID)
			break
		}
		guild, err := scanGuild(rows)
		if err != nil {
			return DirectoryPage{}, err
		}
		page.Guilds = append(page.Guilds, guild)
	}
	return page, rows.Err()
}

// LookupDefinitions reads public guilds by instance ID in the first requested order.
func (s Repository) LookupDefinitions(ctx context.Context, ids []string) ([]Guild, error) {
	if len(ids) > 64 {
		return nil, ErrInvalid
	}
	for _, id := range ids {
		if !keys.Valid(id, 64) {
			return nil, ErrInvalid
		}
	}
	result := make([]Guild, 0, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	rows, err := s.db.QueryContext(ctx, `WITH requested AS (
        SELECT id AS target_id, min(position) AS position
        FROM unnest($1::varchar[]) WITH ORDINALITY AS input(id, position) GROUP BY id
    ) `+guildView+` JOIN requested ON g.id = target_id ORDER BY requested.position`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		guild, err := scanGuild(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, guild)
	}
	return result, rows.Err()
}
