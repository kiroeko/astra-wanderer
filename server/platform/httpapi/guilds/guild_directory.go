package guilds

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func guildDirectoryBounds(query url.Values) (int, int, error) {
	minSize, maxSize := 1, guilds.MaxMembers
	for _, bound := range []struct {
		key    string
		target *int
	}{{"min_size", &minSize}, {"max_size", &maxSize}} {
		if query.Has(bound.key) {
			raw := query.Get(bound.key)
			value, err := strconv.Atoi(raw)
			if err != nil || value < 1 || value > guilds.MaxMembers || strconv.Itoa(value) != raw {
				return 0, 0, guilds.ErrInvalid
			}
			*bound.target = value
		}
	}
	if minSize > maxSize {
		return 0, 0, guilds.ErrInvalid
	}
	return minSize, maxSize, nil
}

func (a endpoints) readGuildDirectory(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	query, limit, err := httpjson.KeysetPageQuery(r, "search", "language", "open", "min_size", "max_size")
	if err != nil {
		return err
	}
	filter := guilds.DirectoryFilter{Search: strings.TrimSpace(query.Get("search")), Language: strings.ToLower(query.Get("language"))}
	if len(filter.Search) > 256 || !utf8.ValidString(filter.Search) || strings.ContainsRune(filter.Search, '\x00') ||
		!guilds.ValidLanguage(filter.Language) {
		return guilds.ErrInvalid
	}
	if query.Has("open") {
		switch query.Get("open") {
		case "true":
			filter.Open = new(true)
		case "false":
			filter.Open = new(false)
		default:
			return guilds.ErrInvalid
		}
	}
	filter.MinSize, filter.MaxSize, err = guildDirectoryBounds(query)
	if err != nil {
		return err
	}
	after, err := parseKeysetCursor(filter.Scope(), query.Get("after"))
	if err != nil {
		return err
	}
	input := GuildDirectoryHookInput{PageHookInput{query.Get("after"), limit},
		filter.Search, filter.Language, query.Get("open"), filter.MinSize, filter.MaxSize}
	page, err := a.ops.Directory.Invoke(r.Context(), user, input,
		func(ctx context.Context, projected GuildDirectoryHookInput) (guilds.DirectoryPage, error) {
			page := projected.PageHookInput
			projected.PageHookInput = input.PageHookInput
			if projected != input || page.Limit < 1 || page.Limit > 100 {
				return guilds.DirectoryPage{}, guilds.ErrInvalid
			}
			if page.Cursor != input.Cursor {
				var err error
				after, err = parseKeysetCursor(filter.Scope(), page.Cursor)
				if err != nil {
					return guilds.DirectoryPage{}, err
				}
			}
			return a.store.Directory(ctx, filter, after, page.Limit)
		})
	return httpjson.OK(w, page, err)
}
