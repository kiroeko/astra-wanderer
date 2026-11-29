package inbox

import (
	"context"
	"database/sql"
)

// RetireAccountTx deletes owned notices and personal references in related
// inboxes while the caller purges the account and its trade records.
func RetireAccountTx(ctx context.Context, tx *sql.Tx, account string, characters []string) error {
	// Social notices can copy the sender's name into another inbox. Trade
	// notices refer to an offer that is about to disappear. Other players'
	// unrelated messages and notifications remain theirs.
	_, err := tx.ExecContext(ctx, `WITH removed AS (
		DELETE FROM notifications WHERE account_id = $1 OR (
			kind IN ('friend_request', 'friend_accepted', 'direct_message', 'party_invite', 'party_join_request',
				'party_join_accepted', 'party_join_rejected', 'guild_invite', 'guild_application')
			AND (body->'data'->>'account_id' = $1 OR body->'data'->>'from' = $1)
		) OR (kind = 'trade_offer' AND EXISTS (SELECT 1 FROM trade_offers o
			WHERE o.id = body->'data'->>'trade_id' AND (o.seller_id = ANY($2::varchar[]) OR o.buyer_id = ANY($2::varchar[]))))
		RETURNING account_id
	) INSERT INTO live_topics (topic) SELECT DISTINCT $3 || account_id FROM removed WHERE account_id <> $1 ORDER BY 1
	ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, account, characters, Topic(""))
	return err
}
