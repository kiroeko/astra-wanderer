package trades

import (
	"context"
	"database/sql"
)

const departingOffers = `seller_id = ANY($1::varchar[]) OR buyer_id = ANY($1::varchar[])`

// DepartingOfferIDsTx identifies offers for use by an installed inbox's
// cleanup. The caller holds the accounts and characters being retired.
func DepartingOfferIDsTx(ctx context.Context, tx *sql.Tx, characters []string) ([]string, error) {
	var ids []string
	err := tx.QueryRowContext(ctx, `SELECT ARRAY(SELECT id FROM trade_offers WHERE `+departingOffers+`)`, characters).Scan(&ids)
	return ids, err
}

func RetireCharactersTx(ctx context.Context, tx *sql.Tx, characters []string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM trade_offers WHERE `+departingOffers, characters)
	return err
}
