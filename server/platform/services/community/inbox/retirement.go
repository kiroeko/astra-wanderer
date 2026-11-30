package inbox

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/topics"
)

// AccountRetiringTx wakes existing inbox subscribers when access is revoked.
func AccountRetiringTx(ctx context.Context, tx *sql.Tx, account string) error {
	return topics.Advance(ctx, tx, Topic(account))
}

// RetireAccountTx deletes owned notices and personal references in other
// inboxes. A host with trading supplies the IDs of offers being removed.
func RetireAccountTx(ctx context.Context, tx *sql.Tx, account string, offers []string) error {
	// Social notices can copy the sender's name into another inbox. Trade
	// notices refer to an offer that is about to disappear. Other players'
	// unrelated messages and notifications remain theirs.
	_, err := tx.ExecContext(ctx, `WITH removed AS (
		DELETE FROM notifications WHERE account_id = $1 OR (
			kind IN ('friend_request', 'friend_accepted', 'direct_message', 'party_invite', 'party_join_request',
				'party_join_accepted', 'party_join_rejected', 'guild_invite', 'guild_application')
			AND (body->'data'->>'account_id' = $1 OR body->'data'->>'from' = $1)
		) OR (kind = 'trade_offer' AND body->'data'->>'trade_id' = ANY($2::varchar[]))
		RETURNING account_id
	) INSERT INTO live_topics (topic) SELECT DISTINCT $3 || account_id FROM removed WHERE account_id <> $1 ORDER BY 1
	ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, account, offers, Topic(""))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM live_topics WHERE topic = $1`, Topic(account))
	return err
}
