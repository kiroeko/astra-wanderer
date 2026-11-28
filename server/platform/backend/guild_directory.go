package backend

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

type guildDirectoryFilter struct {
	search, language string
	open             *bool
	minSize, maxSize int
}

func guildDirectoryBounds(query url.Values) (int, int, error) {
	minSize, maxSize := 1, maxGuildMembers
	for _, bound := range []struct {
		key    string
		target *int
	}{{"min_size", &minSize}, {"max_size", &maxSize}} {
		if query.Has(bound.key) {
			raw := query.Get(bound.key)
			value, err := strconv.Atoi(raw)
			if err != nil || value < 1 || value > maxGuildMembers || strconv.Itoa(value) != raw {
				return 0, 0, ErrInvalid
			}
			*bound.target = value
		}
	}
	if minSize > maxSize {
		return 0, 0, ErrInvalid
	}
	return minSize, maxSize, nil
}

type guildDirectoryPage struct {
	Guilds     []Guild `json:"guilds"`
	NextCursor string  `json:"next_cursor,omitempty"`
}

func (f guildDirectoryFilter) scope() string {
	values := url.Values{"search": {f.search}, "language": {f.language},
		"min_size": {strconv.Itoa(f.minSize)}, "max_size": {strconv.Itoa(f.maxSize)}}
	if f.open != nil {
		values.Set("open", strconv.FormatBool(*f.open))
	}
	return "player-guilds:" + values.Encode()
}

func (a *API) readGuildDirectory(w http.ResponseWriter, r *http.Request, user Identity) error {
	query, limit, err := keysetPageQuery(r, "search", "language", "open", "min_size", "max_size")
	if err != nil {
		return err
	}
	filter := guildDirectoryFilter{search: strings.TrimSpace(query.Get("search")), language: strings.ToLower(query.Get("language"))}
	if len(filter.search) > 256 || !utf8.ValidString(filter.search) || strings.ContainsRune(filter.search, '\x00') ||
		!validGuildLanguage(filter.language) {
		return ErrInvalid
	}
	if query.Has("open") {
		switch query.Get("open") {
		case "true":
			filter.open = new(true)
		case "false":
			filter.open = new(false)
		default:
			return ErrInvalid
		}
	}
	filter.minSize, filter.maxSize, err = guildDirectoryBounds(query)
	if err != nil {
		return err
	}
	after, err := parseKeysetCursor(filter.scope(), query.Get("after"))
	if err != nil {
		return err
	}
	input := GuildDirectoryHookInput{PageHookInput{query.Get("after"), limit},
		filter.search, filter.language, query.Get("open"), filter.minSize, filter.maxSize}
	page, err := runGameREST(a, r, user, "guilds.directory", input,
		func(ctx context.Context, projected GuildDirectoryHookInput) (GuildDirectoryPage, error) {
			page := projected.PageHookInput
			projected.PageHookInput = input.PageHookInput
			if projected != input || page.Limit < 1 || page.Limit > 100 {
				return GuildDirectoryPage{}, ErrInvalid
			}
			if page.Cursor != input.Cursor {
				var err error
				after, err = parseKeysetCursor(filter.scope(), page.Cursor)
				if err != nil {
					return GuildDirectoryPage{}, err
				}
			}
			return a.store.guildDirectory(ctx, filter, after, page.Limit)
		})
	return Respond(w, page, err)
}

func (s *Store) guildDirectory(ctx context.Context, filter guildDirectoryFilter, after string, limit int) (guildDirectoryPage, error) {
	rows, err := s.db.QueryContext(ctx, guildView+` WHERE g.id > $1
		AND ($2::text = '' OR g.id = $2 OR strpos(lower(g.name COLLATE "und-x-icu"), lower($2 COLLATE "und-x-icu")) > 0)
		AND ($3::text = '' OR lower(g.language COLLATE "C") = $3)
		AND ($4::boolean IS NULL OR g.open_join = $4)
		AND size.members BETWEEN $5 AND $6
		ORDER BY g.id LIMIT $7`, after, filter.search, filter.language, filter.open, filter.minSize, filter.maxSize, limit+1)
	if err != nil {
		return guildDirectoryPage{}, err
	}
	defer rows.Close()
	page := guildDirectoryPage{Guilds: make([]Guild, 0, limit)}
	for rows.Next() {
		if len(page.Guilds) == limit {
			page.NextCursor = keysetCursor(filter.scope(), page.Guilds[limit-1].ID)
			break
		}
		guild, err := scanGuild(rows)
		if err != nil {
			return guildDirectoryPage{}, err
		}
		page.Guilds = append(page.Guilds, guild)
	}
	return page, rows.Err()
}
