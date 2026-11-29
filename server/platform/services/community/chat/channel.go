package chat

import (
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

func PlayerChannel(scope, key, account string) (Channel, error) {
	channel := Channel{Scope: scope, Key: key}
	if !keys.Valid(key, 64) {
		return Channel{}, ErrInvalid
	}
	switch scope {
	case "direct":
		if key == account {
			return Channel{}, ErrInvalid
		}
		channel.Peer = key
		channel.Key = min(account, key) + "/" + max(account, key)
	case "world":
		if key != "global" {
			return Channel{}, ErrInvalid
		}
	case "party", "room", "guild":
	default:
		return Channel{}, ErrInvalid
	}
	return channel, nil
}

func OperatorChannel(scope, key string) (Channel, error) {
	switch scope {
	case "world":
		if key != "global" {
			return Channel{}, ErrInvalid
		}
	case "party", "room", "guild":
		if !keys.Valid(key, 64) {
			return Channel{}, ErrInvalid
		}
	case "direct":
		first, second, _ := strings.Cut(key, "/")
		if !keys.Valid(first, 64) || !keys.Valid(second, 64) || first >= second {
			return Channel{}, ErrInvalid
		}
	default:
		return Channel{}, ErrInvalid
	}
	return Channel{Scope: scope, Key: key}, nil
}
