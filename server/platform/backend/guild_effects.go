package backend

import (
	"context"
	"database/sql"
)

// invalidateGuildChat stages the roster visibility change with the guild transaction.
func invalidateGuildChat(ctx context.Context, tx *sql.Tx, guild string) error {
	return markLive(ctx, tx, chatTopic(chatChannel{scope: "guild", key: guild}))
}
