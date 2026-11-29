package keys

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
)

// EncodeCursor binds an anchor to its query scope.
func EncodeCursor(scope, id string) string {
	key := sha256.Sum256([]byte(scope))
	return base64.RawURLEncoding.EncodeToString(append(key[:], id...))
}

// DecodeCursor validates the scope, anchor and canonical encoding.
func DecodeCursor(scope, cursor string, maximum int) (string, bool) {
	if cursor == "" {
		return "", true
	}
	codec := base64.RawURLEncoding.Strict()
	if len(cursor) > codec.EncodedLen(sha256.Size+maximum) {
		return "", false
	}
	data, err := codec.DecodeString(cursor)
	if err != nil || len(data) <= sha256.Size || codec.EncodeToString(data) != cursor {
		return "", false
	}
	key := sha256.Sum256([]byte(scope))
	id := string(data[sha256.Size:])
	if !bytes.Equal(data[:sha256.Size], key[:]) || !Valid(id, maximum) {
		return "", false
	}
	return id, true
}
