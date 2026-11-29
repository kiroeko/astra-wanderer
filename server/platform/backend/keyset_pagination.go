package backend

import (
	"net/http"
	"net/url"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
)

func keysetCursor(scope, id string) string {
	return keys.EncodeCursor(scope, id)
}

func parseKeysetCursor(scope, cursor string) (string, error) {
	return parseKeysetCursorWithLimit(scope, cursor, 64)
}

func parseKeysetCursorWithLimit(scope, cursor string, maximum int) (string, error) {
	id, err := httpjson.KeysetCursor(scope, cursor, maximum)
	if err != nil {
		return "", ErrInvalid
	}
	return id, nil
}

func keysetPageQuery(r *http.Request, extraKeys ...string) (url.Values, int, error) {
	query, limit, err := httpjson.KeysetPageQuery(r, extraKeys...)
	if err != nil {
		return nil, 0, ErrInvalid
	}
	return query, limit, nil
}
