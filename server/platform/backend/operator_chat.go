package backend

import (
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"
)

func parseOperatorChatChannel(scope, key string) (chatChannel, error) {
	switch scope {
	case "world":
		if key != "global" {
			return chatChannel{}, ErrInvalid
		}
	case "party", "room", "guild":
		if !ValidKey(key, 64) {
			return chatChannel{}, ErrInvalid
		}
	case "direct":
		first, second, _ := strings.Cut(key, "/")
		// The canonical pair matches the internal storage key, independent of sender.
		if !ValidKey(first, 64) || !ValidKey(second, 64) || first >= second {
			return chatChannel{}, ErrInvalid
		}
	default:
		return chatChannel{}, ErrInvalid
	}
	return chatChannel{scope: scope, key: key}, nil
}

func parseOperatorChatMessageID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != raw {
		return 0, ErrInvalid
	}
	return id, nil
}

func requireOperatorChatPermissions(ctx context.Context, tx *sql.Tx, actor Identity, keys ...string) error {
	if actor.Scope != "operator" {
		return ErrForbidden
	}
	access, err := readOperatorAccess(ctx, tx, actor)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if !slices.Contains(access.Permissions, key) {
			return ErrForbidden
		}
	}
	return nil
}
