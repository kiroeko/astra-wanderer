package credentials

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
)

func NewToken() (string, [32]byte) {
	var token [32]byte
	rand.Read(token[:])
	return base64.RawURLEncoding.EncodeToString(token[:]), sha256.Sum256(token[:])
}

func TokenHash(token string) ([32]byte, bool) {
	var raw [32]byte
	if len(token) != base64.RawURLEncoding.EncodedLen(len(raw)) {
		return raw, false
	}
	length, err := base64.RawURLEncoding.Strict().Decode(raw[:], []byte(token))
	if err != nil || length != len(raw) {
		return raw, false
	}
	return sha256.Sum256(raw[:]), true
}
