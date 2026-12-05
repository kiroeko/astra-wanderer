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
	Mail []Mail `json:"mail,omitempty"`
}

func (result Delivery) Valid() bool {
	if len(result.Items)+len(result.Currencies) > 0 {
		return len(result.Mail) == 0 && validReward(result.RewardBundle)
	}
	var periods [2]bool
	ids := make(map[int64]bool, len(result.Mail))
	for _, message := range result.Mail {
		period := 0
		if message.ExpiresAt != nil {
			period = 1
		}
		if len(message.Attachments) == 0 || !message.valid() || periods[period] || ids[message.ID] {
			return false
		}
		ids[message.ID], periods[period] = true, true
	}
	return true
}

// DeliverReward applies a whole authored grant to stock or to attachment mail.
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
	return w.deliver(ctx, primary, source, receipt, reward, false, nil)
}

func (w Writer) deliver(ctx context.Context, primary, source, receipt string, reward RewardBundle, mailOnly bool, mailText *MailText) (Delivery, error) {
	if w.tx == nil || !ValidCurrency(primary) || !validReceipt(source, receipt) || !validReward(reward) || mailOnly && !w.shared ||
		mailText != nil && (!mailOnly || !mailText.valid()) {
		return Delivery{}, ErrInvalid
	}
	request := struct {
		RewardBundle
		ByMail   bool      `json:"by_mail,omitempty"`
		MailText *MailText `json:"mail_text,omitempty"`
	}{reward, mailOnly, mailText}
	var result Delivery
	if found, err := w.readDelivery(ctx, source, receipt, request, &result); err != nil || found {
		return result, err
	}
	rules, err := w.inventoryRules(ctx)
	if err != nil {
		return Delivery{}, err
	}
	if w.shared {
		if err := rules.ValidateReward(reward); err != nil {
			return Delivery{}, err
		}
	}
	lines, err := w.rewardLines(ctx, rules, reward)
	if err != nil {
		return Delivery{}, err
	}
	if mailOnly {
		result.Mail, err = w.queueRewardMail(ctx, rules, source, mailText, lines)
	} else {
		var plan rewardPlan
		plan, err = w.planReward(ctx, rules, primary, lines, 0)
		switch {
		case err == nil:
			result.RewardBundle = plan.bundle
			err = w.applyReward(ctx, rules, source, receipt, plan)
		case w.shared && (errors.Is(err, ErrInventoryLimit) || errors.Is(err, ErrBalanceLimit)):
			result.Mail, err = w.queueRewardMail(ctx, rules, source, nil, lines)
		}
	}
	if err != nil {
		return Delivery{}, err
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

// ValidateReward checks whether each attachment group can fit an empty
// backpack. Current stock and balances are checked by the transaction.
func (rules InventoryRules) ValidateReward(reward RewardBundle) error {
	if !reward.Valid() {
		return ErrInvalid
	}
	type group struct {
		category  Category
		permanent bool
	}
	slots := make(map[group]int64)
	for _, item := range reward.Items {
		definition := rules.Definition(item.Key)
		category := definition.Category
		if definition.GrantDisabled {
			return fmt.Errorf("item %q is unavailable: %w", item.Key, ErrInvalid)
		}
		if (category == Material || category == Food) && item.Quantity > StackLimit {
			return fmt.Errorf("item %q exceeds its stack limit: %w", item.Key, ErrInvalid)
		}
		key := group{category: category, permanent: permanentAttachment(category, definition.Rarity)}
		cost := int64(1)
		if category.equipment() {
			cost = item.Quantity
		}
		if cost > int64(rules.Limits[category])-slots[key] {
			return fmt.Errorf("attachments exceed the %s category limit: %w", category, ErrInvalid)
		}
		slots[key] += cost
	}
	return nil
}

func (w Writer) rewardLines(ctx context.Context, rules InventoryRules, reward RewardBundle) ([]Attachment, error) {
	lines := make([]Attachment, 0, len(reward.Items)+len(reward.Currencies))
	for _, item := range reward.Items {
		definition := rules.Definition(item.Key)
		if definition.GrantDisabled {
			return nil, ErrInvalid
		}
		category := definition.Category
		quantity := uint64(item.Quantity)
		if category == Important {
			space, err := w.itemSpace(ctx, rules, item.Key, 0, nil)
			if err != nil {
				return nil, err
			}
			if space.duplicate {
				continue
			}
			quantity = 1
		}
		lines = append(lines, Attachment{Category: category, Key: item.Key, Quantity: quantity})
	}
	for _, key := range slices.Sorted(maps.Keys(reward.Currencies)) {
		lines = append(lines, Attachment{Category: Currency, Key: key, Quantity: reward.Currencies[key]})
	}
	return lines, nil
}

type rewardPlan struct {
	bundle        RewardBundle
	wallet, after WalletBalances
}

func (w Writer) planReward(ctx context.Context, rules InventoryRules, primary string, lines []Attachment, mailID int64) (rewardPlan, error) {
	var plan rewardPlan
	openSlots := make(map[Category]int64)
	for _, line := range lines {
		if line.Category == Currency {
			if plan.wallet == nil {
				var err error
				plan.wallet, err = ReadWallet(ctx, w.tx, w.character)
				if err != nil {
					return rewardPlan{}, err
				}
				plan.after = make(WalletBalances)
				plan.bundle.Currencies = make(WalletBalances)
			}
			before, cap := plan.wallet[line.Key], w.walletLimit()
			if before > cap || line.Quantity > cap-before {
				return rewardPlan{}, ErrBalanceLimit
			}
			plan.after[line.Key] = before + line.Quantity
			plan.bundle.Currencies[line.Key] = line.Quantity
			continue
		}
		space, err := w.itemSpace(ctx, rules, line.Key, mailID, openSlots)
		if err != nil {
			return rewardPlan{}, err
		}
		if rules.Definition(line.Key).Category != line.Category || space.duplicate || line.Quantity > uint64(space.quantity) {
			return rewardPlan{}, ErrInventoryLimit
		}
		if space.needsSlot {
			slots := int64(1)
			if line.Category.equipment() {
				slots = int64(line.Quantity)
			}
			openSlots[line.Category] -= slots
		}
		plan.bundle.Items = append(plan.bundle.Items, ItemStack{Key: line.Key, Quantity: int64(line.Quantity)})
	}
	if !w.shared && len(plan.after) > 0 {
		deltas := make(WalletAmounts, len(plan.bundle.Currencies))
		for key, amount := range plan.bundle.Currencies {
			deltas[key] = int64(amount)
		}
		if _, err := w.planWallet(ctx, primary, deltas); err != nil {
			return rewardPlan{}, err
		}
	}
	return plan, nil
}

func (w Writer) applyReward(ctx context.Context, rules InventoryRules, source, receipt string, plan rewardPlan) error {
	for _, item := range plan.bundle.Items {
		if err := w.addStock(ctx, item, rules.Definition(item.Key).Category); err != nil {
			return err
		}
	}
	var firstItem ItemStack
	if len(plan.bundle.Items) > 0 {
		firstItem = plan.bundle.Items[0]
		for _, item := range plan.bundle.Items[1:] {
			if err := recordItemChange(ctx, w.tx, w.character, source, deliveryLedgerKey(receipt, "item/"+item.Key), item); err != nil {
				return err
			}
		}
	}
	if len(plan.after) > 0 {
		return w.writeExactWallet(ctx, source, receipt, plan.wallet, plan.after, firstItem)
	}
	if firstItem.Quantity > 0 {
		return recordItemChange(ctx, w.tx, w.character, source, receipt, firstItem)
	}
	return nil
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

// CheckItemDelivery checks the asset evidence referenced by a game result.
// Mailed items are represented by the delivery receipt until collected.
func CheckItemDelivery(ctx context.Context, db inventoryOwnerReader, character, source, receipt string,
	expected json.RawMessage) (bool, error) {
	var delivery Delivery
	if err := json.Unmarshal(expected, &delivery); err != nil {
		return false, err
	}
	if !delivery.Valid() || len(delivery.Currencies) != 0 {
		return false, nil
	}
	var matches bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM asset_deliveries
		WHERE character_id=$1 AND source=$2 AND receipt_id=$3 AND result=$4::jsonb)`,
		character, source, receipt, expected).Scan(&matches)
	if err != nil || !matches {
		return false, err
	}
	for i, item := range delivery.Items {
		key := receipt
		if i > 0 {
			key = deliveryLedgerKey(receipt, "item/"+item.Key)
		}
		err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM asset_ledger
			WHERE character_id=$1 AND source=$2 AND receipt_id=$3 AND wallet_delta_count=0
			AND item_key=$4 AND item_delta=$5)`, character, source, key, item.Key, item.Quantity).Scan(&matches)
		if err != nil || !matches {
			return false, err
		}
	}
	return true, nil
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
