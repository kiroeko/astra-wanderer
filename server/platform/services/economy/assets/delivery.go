package assets

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

type RewardBundle struct {
	Items      []ItemStack    `json:"items,omitempty"`
	Currencies WalletBalances `json:"currencies,omitempty"`
}

func (reward RewardBundle) Valid() bool { return validReward(reward) }

type Delivery struct {
	RewardBundle
	MailID int64        `json:"mail_id,string,omitempty"`
	Mailed []Attachment `json:"mailed,omitempty"`
}

func (result Delivery) Valid() bool {
	if (result.MailID > 0) != (len(result.Mailed) > 0) || result.MailID < 0 {
		return false
	}
	if len(result.Items)+len(result.Currencies) > 0 && !validReward(result.RewardBundle) {
		return false
	}
	for _, line := range result.Mailed {
		if !keys.Valid(line.Key, 64) || line.Quantity == 0 {
			return false
		}
	}
	return true
}

// DeliverReward applies an authored grant; direct awards can split into stock and mail.
func (w Writer) DeliverReward(ctx context.Context, primary, source, receipt string, credits WalletAmounts, items []ItemStack) (Delivery, error) {
	reward, err := authoredReward(credits, items)
	if err != nil {
		return Delivery{}, err
	}
	return w.Deliver(ctx, primary, source, receipt, reward)
}

func authoredReward(credits WalletAmounts, items []ItemStack) (RewardBundle, error) {
	reward := RewardBundle{Items: items, Currencies: make(WalletBalances, len(credits))}
	for key, amount := range credits {
		if amount <= 0 {
			return RewardBundle{}, ErrInvalid
		}
		reward.Currencies[key] = uint64(amount)
	}
	return reward, nil
}

func (w Writer) Deliver(ctx context.Context, primary, source, receipt string, reward RewardBundle) (Delivery, error) {
	return w.deliver(ctx, primary, source, receipt, reward, false)
}

func (w Writer) deliver(ctx context.Context, primary, source, receipt string, reward RewardBundle, mailOnly bool) (Delivery, error) {
	if w.tx == nil || !ValidCurrency(primary) || !validReceipt(source, receipt) || !validReward(reward) || mailOnly && !w.shared {
		return Delivery{}, ErrInvalid
	}
	request := struct {
		RewardBundle
		ByMail bool `json:"by_mail,omitempty"`
	}{reward, mailOnly}
	var result Delivery
	if found, err := w.readDelivery(ctx, source, receipt, request, &result); err != nil || found {
		return result, err
	}
	rules, err := w.inventoryRules(ctx)
	if err != nil {
		return Delivery{}, err
	}
	lines := rewardLines(rules, reward)
	if mailOnly {
		for _, line := range lines {
			if line.Category == Important {
				_, duplicate, err := w.itemSpace(ctx, rules, line.Key, 0)
				if err != nil {
					return Delivery{}, err
				}
				if duplicate {
					continue
				}
			}
			result.Mailed = append(result.Mailed, line)
		}
	} else {
		result.RewardBundle, result.Mailed, err = w.receive(ctx, rules, primary, source, receipt, lines, 0)
	}
	if err != nil {
		return Delivery{}, err
	}
	if len(result.Mailed) > 0 {
		if !w.shared {
			if result.Mailed[0].Category == Currency {
				return Delivery{}, ErrBalanceLimit
			}
			return Delivery{}, ErrInventoryLimit
		}
		result.MailID, result.Mailed, err = w.queueMail(ctx, source, result.Mailed)
		if err != nil {
			return Delivery{}, err
		}
	}
	err = w.recordDelivery(ctx, source, receipt, request, result)
	return result, err
}

func validReward(reward RewardBundle) bool {
	if len(reward.Items)+len(reward.Currencies) == 0 || len(reward.Currencies) > MaxWalletCurrencies || len(reward.Items) > 128 {
		return false
	}
	seen := make(map[string]bool, len(reward.Items))
	for _, item := range reward.Items {
		if !keys.Valid(item.Key, 64) || seen[item.Key] || item.Quantity <= 0 || item.Quantity > MaxWalletBalance {
			return false
		}
		seen[item.Key] = true
	}
	for key, amount := range reward.Currencies {
		if !ValidCurrency(key) || amount == 0 {
			return false
		}
	}
	return true
}

func rewardLines(rules InventoryRules, reward RewardBundle) []Attachment {
	lines := make([]Attachment, 0, len(reward.Items)+len(reward.Currencies))
	for _, item := range reward.Items {
		category := rules.Definition(item.Key).Category
		quantity := uint64(item.Quantity)
		if category == Important {
			quantity = 1
		}
		lines = append(lines, Attachment{Category: category, Key: item.Key, Quantity: quantity})
	}
	for _, key := range slices.Sorted(maps.Keys(reward.Currencies)) {
		lines = append(lines, Attachment{Category: Currency, Key: key, Quantity: reward.Currencies[key]})
	}
	return lines
}

func (w Writer) receive(ctx context.Context, rules InventoryRules, primary, source, receipt string, lines []Attachment, mailID int64) (RewardBundle, []Attachment, error) {
	var credited RewardBundle
	var remaining []Attachment
	var err error
	var wallet WalletBalances
	var updated WalletBalances
	for _, line := range lines {
		var accepted uint64
		if line.Category == Currency {
			if wallet == nil {
				wallet, err = ReadWallet(ctx, w.tx, w.character)
				if err != nil {
					return RewardBundle{}, nil, err
				}
				updated = make(WalletBalances)
			}
			before := wallet[line.Key]
			cap := w.walletLimit()
			if before < cap {
				accepted = min(line.Quantity, cap-before)
			}
			if accepted > 0 {
				if credited.Currencies == nil {
					credited.Currencies = make(WalletBalances)
				}
				updated[line.Key] = before + accepted
				credited.Currencies[line.Key] = accepted
			}
		} else {
			space, duplicate, err := w.itemSpace(ctx, rules, line.Key, mailID)
			if err != nil {
				return RewardBundle{}, nil, err
			}
			if duplicate && mailID == 0 {
				continue
			}
			accepted = min(uint64(space), line.Quantity)
			if accepted > 0 {
				item := ItemStack{Key: line.Key, Quantity: int64(accepted)}
				if err := w.addStock(ctx, item, line.Category); err != nil {
					return RewardBundle{}, nil, err
				}
				credited.Items = append(credited.Items, item)
			}
		}
		if accepted < line.Quantity {
			line.Quantity -= accepted
			remaining = append(remaining, line)
		}
	}
	var firstItem ItemStack
	if len(credited.Items) > 0 {
		firstItem = credited.Items[0]
		for _, item := range credited.Items[1:] {
			if err := recordItemChange(ctx, w.tx, w.character, source, deliveryLedgerKey(receipt, "item/"+item.Key), item); err != nil {
				return RewardBundle{}, nil, err
			}
		}
	}
	if len(updated) > 0 {
		if !w.shared {
			deltas := make(WalletAmounts, len(credited.Currencies))
			for key, amount := range credited.Currencies {
				deltas[key] = int64(amount)
			}
			if _, err := w.planWallet(ctx, primary, deltas); err != nil {
				return RewardBundle{}, nil, err
			}
		}
		if err := w.writeExactWallet(ctx, source, receipt, wallet, updated, firstItem); err != nil {
			return RewardBundle{}, nil, err
		}
	} else if firstItem.Quantity > 0 {
		if err := recordItemChange(ctx, w.tx, w.character, source, receipt, firstItem); err != nil {
			return RewardBundle{}, nil, err
		}
	}
	return credited, remaining, nil
}

// Ledger lines remain signed. A uint64 credit or restoration may need two extra lines.
func (w Writer) writeExactWallet(ctx context.Context, source, receipt string, before, after WalletBalances, item ItemStack) error {
	type movement struct {
		amount uint64
		debit  bool
	}
	pending := make(map[string]movement, len(after))
	for key, final := range after {
		initial := before[key]
		if initial > final {
			pending[key] = movement{amount: initial - final, debit: true}
		} else if final > initial {
			pending[key] = movement{amount: final - initial}
		}
	}
	for index := 0; len(pending) > 0; index++ {
		batch := slices.Sorted(maps.Keys(pending))
		batch = batch[:min(len(batch), maxWalletDeltas)]
		deltas := make(WalletAmounts, len(batch))
		for _, key := range batch {
			move := pending[key]
			amount := min(move.amount, uint64(math.MaxInt64))
			delta := int64(amount)
			if move.debit {
				delta = -delta
			}
			deltas[key] = delta
			move.amount -= amount
			if move.amount == 0 {
				delete(pending, key)
			} else {
				pending[key] = move
			}
		}
		key := receipt
		if index != 0 {
			key = deliveryLedgerKey(receipt, fmt.Sprintf("wallet/%d", index))
		}
		if err := recordChange(ctx, w.tx, w.character, source, key, deltas, item); err != nil {
			return err
		}
		item = ItemStack{}
	}
	return writeWalletBalances(ctx, w.tx, w.character, after)
}

func deliveryLedgerKey(receipt, suffix string) string {
	digest := sha256.Sum256([]byte(receipt + "\x00" + suffix))
	return hex.EncodeToString(digest[:])
}

func (w Writer) readDelivery(ctx context.Context, source, key string, request, decoded any) (bool, error) {
	encoded, err := json.Marshal(request)
	if err != nil {
		return false, err
	}
	var matches bool
	var raw []byte
	err = w.tx.QueryRowContext(ctx, `SELECT request_data=$4::jsonb,result FROM asset_deliveries
		WHERE character_id=$1 AND source=$2 AND receipt_id=$3`, w.character, source, key, encoded).Scan(&matches, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !matches {
		return false, ErrReceiptConflict
	}
	return true, json.Unmarshal(raw, decoded)
}

func (w Writer) recordDelivery(ctx context.Context, source, key string, request, result any) error {
	encoded, err := json.Marshal(request)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = w.tx.ExecContext(ctx, `INSERT INTO asset_deliveries (character_id,source,receipt_id,request_data,result)
		VALUES ($1,$2,$3,$4::jsonb,$5::jsonb)`, w.character, source, key, encoded, raw)
	return err
}
