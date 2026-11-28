package backend

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"slices"
	"strconv"
)

func keysetCursor(scope, id string) string {
	key := sha256.Sum256([]byte(scope))
	return base64.RawURLEncoding.EncodeToString(append(key[:], id...))
}

func parseKeysetCursor(scope, cursor string) (string, error) {
	return parseKeysetCursorWithLimit(scope, cursor, 64)
}

func parseKeysetCursorWithLimit(scope, cursor string, maximum int) (string, error) {
	if cursor == "" {
		return "", nil
	}
	codec := base64.RawURLEncoding.Strict()
	if len(cursor) > codec.EncodedLen(sha256.Size+maximum) {
		return "", ErrInvalid
	}
	data, err := codec.DecodeString(cursor)
	if err != nil || len(data) <= sha256.Size || codec.EncodeToString(data) != cursor {
		return "", ErrInvalid
	}
	key := sha256.Sum256([]byte(scope))
	id := string(data[sha256.Size:])
	if !bytes.Equal(data[:sha256.Size], key[:]) || !ValidKey(id, maximum) {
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
