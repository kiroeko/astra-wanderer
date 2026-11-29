package assets

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

// ErrReceiptConflict reports reuse of a request key with different content.
var ErrReceiptConflict = errors.New("asset receipt request differs")

type Grant struct {
	Currencies WalletAmounts `json:"currencies"`
	Item       ItemStack     `json:"item"`
	Reason     string        `json:"reason"`
}

type GrantReceipt struct {
	ID          string `json:"id"`
	CharacterID string `json:"character_id"`
	OperatorID  string `json:"operator_id"`
	RequestKey  string `json:"request_key"`
	Grant
	At time.Time `json:"at"`
}

// Normalize validates the values of a grant before authorization and posting.
func (grant Grant) Normalize() (Grant, error) {
	grant.Reason = strings.TrimSpace(grant.Reason)
	if len(grant.Currencies) > MaxWalletCurrencies || grant.Item.Quantity < 0 || grant.Item.Quantity > 1_000_000 ||
		len(grant.Currencies) == 0 && grant.Item.Quantity == 0 || len(grant.Reason) == 0 || len(grant.Reason) > 512 ||
		!utf8.ValidString(grant.Reason) || strings.ContainsRune(grant.Reason, '\x00') ||
		grant.Item.Quantity == 0 && grant.Item.Key != "" || grant.Item.Quantity > 0 && !keys.Valid(grant.Item.Key, 64) {
		return Grant{}, ErrInvalid
	}
	for key, amount := range grant.Currencies {
		if !ValidCurrency(key) || amount <= 0 || amount > 1_000_000 {
			return Grant{}, ErrInvalid
		}
	}
	if grant.Currencies == nil {
		grant.Currencies = WalletAmounts{}
	}
	return grant, nil
}

const grantColumns = "id, character_id, operator_id, request_key, currency_deltas, item_key, quantity, reason, created_at"

func scanGrant(row interface{ Scan(...any) error }) (GrantReceipt, error) {
	var result GrantReceipt
	var currencies []byte
	err := row.Scan(&result.ID, &result.CharacterID, &result.OperatorID, &result.RequestKey,
		&currencies, &result.Item.Key, &result.Item.Quantity, &result.Reason, &result.At)
	if err == nil {
		err = json.Unmarshal(currencies, &result.Currencies)
	}
	return result, err
}

// PostGrant records a normalized grant, credits its assets and records their
// ledger movements. The caller holds the character asset lock, and can append
// effects to the supplied transaction when created is true.
func PostGrant(ctx context.Context, tx *sql.Tx, character, primaryCurrency, operator, request string,
	input Grant,
) (GrantReceipt, bool, error) {
	previous, err := scanGrant(tx.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM operator_grants
		WHERE character_id = $1 AND request_key = $2`, character, request))
	if err == nil {
		if previous.Item != input.Item || previous.Reason != input.Reason || !maps.Equal(previous.Currencies, input.Currencies) {
			return GrantReceipt{}, false, ErrReceiptConflict
		}
		return previous, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return GrantReceipt{}, false, err
	}
	id := rand.Text()
	currencies, err := json.Marshal(input.Currencies)
	if err != nil {
		return GrantReceipt{}, false, err
	}
	receipt, err := scanGrant(tx.QueryRowContext(ctx, `INSERT INTO operator_grants
		(id, character_id, operator_id, request_key, currency_deltas, item_key, quantity, reason)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING `+grantColumns,
		id, character, operator, request, currencies, input.Item.Key, input.Item.Quantity, input.Reason))
	if err != nil {
		return GrantReceipt{}, false, err
	}
	if input.Item.Quantity > 0 {
		if err := AddItem(ctx, tx, character, input.Item); err != nil {
			return GrantReceipt{}, false, err
		}
	}
	if _, err := Apply(ctx, tx, character, primaryCurrency, "grant", id, input.Currencies, input.Item); err != nil {
		return GrantReceipt{}, false, err
	}
	return receipt, true, nil
}
