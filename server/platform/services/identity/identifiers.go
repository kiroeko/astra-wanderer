package identity

import (
	"net/mail"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

func NormalizeEmail(email string) (string, bool) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || len(email) > 254 {
		return "", false
	}
	for _, value := range email {
		if value > 127 {
			return "", false
		}
	}
	address, err := mail.ParseAddress(email)
	return email, err == nil && address.Address == email && address.Name == ""
}

func NormalizeOptionalEmail(email string) (string, bool) {
	if strings.TrimSpace(email) == "" {
		return "", true
	}
	return NormalizeEmail(email)
}

func NormalizeUsername(username string) (string, bool) {
	username = strings.TrimSpace(username)
	if len(username) < 3 || !keys.Valid(username, 32) {
		return "", false
	}
	return strings.ToLower(username), true
}
