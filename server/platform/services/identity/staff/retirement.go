package staff

import (
	"context"
	"database/sql"
)

func RetireAccountManagementTx(ctx context.Context, tx *sql.Tx, account string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM account_notes WHERE account_id = $1 OR author_id = $1`, account); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM operator_invitations WHERE inviter_id = $1`, account)
	return err
}

// AnonymizeAccountHistoryTx preserves request keys and the operator's
// deletion audit entry while removing the departed account's personal data.
func AnonymizeAccountHistoryTx(ctx context.Context, tx *sql.Tx, account string, characters []string, deletionAction string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE operator_mutation_receipts r SET response_data = CASE
			WHEN r.response_data->>'account_id' = $1 OR r.response_data->>'character_id' = ANY($2::varchar[]) THEN '{}'::jsonb
			ELSE jsonb_set(r.response_data, '{applications}', (
				SELECT COALESCE(jsonb_agg(item ORDER BY ord), '[]'::jsonb)
				FROM jsonb_array_elements(NULLIF(r.response_data->'applications', 'null'::jsonb)) WITH ORDINALITY AS applications(item, ord)
				WHERE item->>'account_id' IS DISTINCT FROM $1)) END
			WHERE r.response_data->>'account_id' = $1 OR r.response_data->>'character_id' = ANY($2::varchar[])
			OR r.response_data->'applications' @> jsonb_build_array(jsonb_build_object('account_id', $1::text))`, account, characters); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE audit_log SET details = '{}'::jsonb WHERE actor_id = $1
			OR (target = $1 AND action <> $3) OR target = ANY($2::varchar[])
			OR details->>'account_id' = $1 OR details->>'character_id' = ANY($2::varchar[])
			OR details->'change'->>'account_id' = $1 OR details->'change'->>'other_account_id' = $1
			OR details->'change'->'accounts' ? $1 OR details->'change'->>'character_id' = ANY($2::varchar[])
			OR details->'change'->>'participant_id' = $1 OR details->'change'->>'participant_id' = ANY($2::varchar[])`, account, characters, deletionAction)
	return err
}
