package backend

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

func keysetCursor(scope, id string) string {
	return keys.EncodeCursor(scope, id)
}

func parseKeysetCursor(scope, cursor string) (string, error) {
	return parseKeysetCursorWithLimit(scope, cursor, 64)
}

func parseKeysetCursorWithLimit(scope, cursor string, maximum int) (string, error) {
	id, ok := keys.DecodeCursor(scope, cursor, maximum)
	if !ok {
		return "", ErrInvalid
	}
	return id, nil
}

func keysetPageQuery(r *http.Request, extraKeys ...string) (url.Values, int, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, 0, ErrInvalid
	}
	for key, values := range query {
		if len(values) != 1 || key != "after" && key != "limit" && !slices.Contains(extraKeys, key) {
			return nil, 0, ErrInvalid
		}
	}
	limit := 32
	if query.Has("limit") {
		raw := query.Get("limit")
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 100 || strconv.Itoa(limit) != raw {
			return nil, 0, ErrInvalid
		}
	}
	return query, limit, nil
}
