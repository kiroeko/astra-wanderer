package parties

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

func RetireAccountTx(ctx context.Context, tx *sql.Tx, account string) error {
	var party, leader string
	err := tx.QueryRowContext(ctx, `SELECT p.id, p.leader_id FROM parties p
		WHERE p.leader_id = $1 OR EXISTS (SELECT 1 FROM party_members m WHERE m.party_id = p.id AND m.account_id = $1)
		FOR UPDATE`, account).Scan(&party, &leader)
	if err != nil && !postgres.IsMissing(err) {
		return err
	}
	if party != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM party_members WHERE party_id = $1 AND account_id = $2`, party, account); err != nil {
			return err
		}
		if leader == account {
			var successor string
			err := tx.QueryRowContext(ctx, `SELECT account_id FROM party_members WHERE party_id = $1
				ORDER BY joined_at, account_id LIMIT 1`, party).Scan(&successor)
			if postgres.IsMissing(err) {
				_, err = tx.ExecContext(ctx, `DELETE FROM parties WHERE id = $1`, party)
			} else if err == nil {
				_, err = tx.ExecContext(ctx, `UPDATE parties SET leader_id = $2 WHERE id = $1`, party, successor)
			}
			if err != nil {
				return err
			}
		}
		if err := PublishChangeTx(ctx, tx, party); err != nil {
			return err
		}
	}
	for _, query := range []string{
		`DELETE FROM party_invites WHERE inviter_id = $1 OR target_id = $1`,
		`DELETE FROM party_data_messages WHERE sender_account_id = $1`,
	} {
		if _, err := tx.ExecContext(ctx, query, account); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM live_topics WHERE topic = $1`, Topic(account))
	return err
}
