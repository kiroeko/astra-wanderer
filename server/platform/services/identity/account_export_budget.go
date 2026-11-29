package identity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// ErrAccountExportTooLarge reports that a complete snapshot did not fit.
var ErrAccountExportTooLarge = errors.New("account export exceeds its size limit")

// AccountExportBudget is shared by all domain sections of an account snapshot.
type AccountExportBudget struct {
	rows, bytes int
}

func NewAccountExportBudget(rows, bytes int) *AccountExportBudget {
	return &AccountExportBudget{rows: rows, bytes: bytes}
}

func (budget *AccountExportBudget) BytesRemaining() int {
	return budget.bytes
}

// ReadSection reads a projection with the remaining shared snapshot budget.
// The caller's query must bind the account as its first argument.
func (budget *AccountExportBudget) ReadSection(ctx context.Context, tx *sql.Tx, accountID, query string) ([]json.RawMessage, error) {
	// Request one overflow row to distinguish a full section from a truncated
	// one. SQL withholds bodies beyond the remaining byte budget even if
	// closing the result drains more rows.
	rows, err := tx.QueryContext(ctx, `SELECT
		CASE WHEN sum(octet_length(payload)) OVER (ROWS UNBOUNDED PRECEDING) <= $3 THEN payload END
		FROM (SELECT row_to_json(export_row)::text AS payload FROM (`+query+` LIMIT $2) export_row) encoded`,
		accountID, budget.rows+1, budget.bytes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]json.RawMessage, 0)
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		if payload == nil || len(payload) > budget.bytes || budget.rows == 0 {
			return nil, ErrAccountExportTooLarge
		}
		budget.rows--
		budget.bytes -= len(payload)
		result = append(result, json.RawMessage(payload))
	}
	return result, rows.Err()
}
