package parties

import (
	"context"
	"database/sql"
)

func Topic(account string) string { return "party:" + account }

func PublishChangeTx(ctx context.Context, tx *sql.Tx, partyID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO live_topics (topic)
		SELECT CONCAT('party:', account_id) FROM party_members WHERE party_id = $1 ORDER BY account_id
		ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, partyID)
	return err
}
