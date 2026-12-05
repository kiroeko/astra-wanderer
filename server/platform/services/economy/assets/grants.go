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
	ByMail     bool          `json:"by_mail,omitempty"`
	MailText   *MailText     `json:"mail_text,omitempty"`
}

type GrantReceipt struct {
	ID          string `json:"id"`
	CharacterID string `json:"character_id"`
	OperatorID  string `json:"operator_id"`
	RequestKey  string `json:"request_key"`
	Grant
	At       time.Time `json:"at"`
	Delivery *Delivery `json:"delivery,omitempty"`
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
	if grant.MailText != nil {
		text := grant.MailText.normalized()
		if !grant.ByMail || !text.valid() {
			return Grant{}, ErrInvalid
		}
		grant.MailText = &text
	}
	return grant, nil
}

const grantColumns = "id, character_id, operator_id, request_key, currency_deltas, item_key, quantity, reason, created_at,by_mail,mail_text,delivery"

func scanGrant(row interface{ Scan(...any) error }) (GrantReceipt, error) {
	var result GrantReceipt
	var currencies, mailText, delivery []byte
	err := row.Scan(&result.ID, &result.CharacterID, &result.OperatorID, &result.RequestKey,
		&currencies, &result.Item.Key, &result.Item.Quantity, &result.Reason, &result.At, &result.ByMail, &mailText, &delivery)
	if err == nil {
		err = json.Unmarshal(currencies, &result.Currencies)
	}
	if err == nil && delivery != nil {
		err = json.Unmarshal(delivery, &result.Delivery)
	}
	if err == nil && mailText != nil {
		err = json.Unmarshal(mailText, &result.MailText)
	}
	return result, err
}

// PostGrant applies and records an operator grant. The use case can append
// audit and notification effects to the transaction when created is true.
func (w Writer) PostGrant(ctx context.Context, primaryCurrency, operator, request string,
	input Grant,
) (GrantReceipt, bool, error) {
	if w.tx == nil || !keys.Valid(operator, 64) || !keys.Valid(request, 64) {
		return GrantReceipt{}, false, ErrInvalid
	}
	input, err := input.Normalize()
	if err != nil {
		return GrantReceipt{}, false, err
	}
	previous, err := scanGrant(w.tx.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM operator_grants
		WHERE character_id = $1 AND request_key = $2`, w.character, request))
	if err == nil {
		if previous.Item != input.Item || previous.Reason != input.Reason || previous.ByMail != input.ByMail ||
			!maps.Equal(previous.Currencies, input.Currencies) || !sameMailText(previous.MailText, input.MailText) {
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
	var deliveryJSON, mailText []byte
	if input.MailText != nil {
		mailText, err = json.Marshal(input.MailText)
		if err != nil {
			return GrantReceipt{}, false, err
		}
	}
	if w.shared {
		var items []ItemStack
		if input.Item.Quantity > 0 {
			items = append(items, input.Item)
		}
		reward, err := authoredReward(input.Currencies, items)
		if err != nil {
			return GrantReceipt{}, false, err
		}
		delivery, err := w.deliver(ctx, primaryCurrency, "grant", id, reward, input.ByMail, input.MailText)
		if err != nil {
			return GrantReceipt{}, false, err
		}
		deliveryJSON, err = json.Marshal(delivery)
		if err != nil {
			return GrantReceipt{}, false, err
		}
	} else if input.ByMail {
		return GrantReceipt{}, false, ErrInvalid
	} else if err := w.CreditReward(ctx, primaryCurrency, "grant", id, input.Currencies, input.Item); err != nil {
		return GrantReceipt{}, false, err
	}
	receipt, err := scanGrant(w.tx.QueryRowContext(ctx, `INSERT INTO operator_grants
		(id, character_id, operator_id, request_key, currency_deltas, item_key, quantity, reason,by_mail,mail_text,delivery)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8,$9,$10::jsonb,$11::jsonb) RETURNING `+grantColumns,
		id, w.character, operator, request, currencies, input.Item.Key, input.Item.Quantity, input.Reason, input.ByMail, mailText, deliveryJSON))
	return receipt, err == nil, err
}

func sameMailText(a, b *MailText) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
