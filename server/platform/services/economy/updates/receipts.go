package updates

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

const LedgerSource = "multi-update"

type receiptReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func ReadReceipt(ctx context.Context, query receiptReader, key string, digest [32]byte) (json.RawMessage, error) {
	return scanReceipt(query.QueryRowContext(ctx, `SELECT payload_hash, response_data FROM multi_update_receipts WHERE request_key = $1`, key), digest)
}

func scanReceipt(row *sql.Row, digest [32]byte) (json.RawMessage, error) {
	var previous, response []byte
	err := row.Scan(&previous, &response)
	if postgres.IsMissing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(previous, digest[:]) {
		return nil, postgres.ErrConflict
	}
	return response, nil
}

// ApplyTx claims the operation after the use case has locked its accounts.
// Account retirement takes the same account-before-receipt lock order.
func ApplyTx(ctx context.Context, tx *sql.Tx, key string, digest [32]byte,
	apply func() (json.RawMessage, error)) (json.RawMessage, error) {
	response, err := scanReceipt(tx.QueryRowContext(ctx, `INSERT INTO multi_update_receipts (request_key, payload_hash) VALUES ($1, $2)
		ON CONFLICT (request_key) DO UPDATE SET request_key = EXCLUDED.request_key RETURNING payload_hash, response_data`, key, digest[:]), digest)
	if err != nil || response != nil {
		return response, err
	}
	response, err = apply()
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE multi_update_receipts SET response_data = $1 WHERE request_key = $2`, response, key)
	return response, err
}
