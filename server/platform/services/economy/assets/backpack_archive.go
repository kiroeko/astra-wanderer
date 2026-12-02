package assets

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type BackpackArchive struct {
	Currencies WalletBalances `json:"currencies"`
	Items      []Stock        `json:"items"`
	Equipment  []Equipment    `json:"equipment"`
	Mail       []Mail         `json:"mail"`
}

func ExportBackpack(ctx context.Context, query inventoryReader, character string) (BackpackArchive, error) {
	bag, err := ReadBackpack(ctx, query, character)
	if err != nil {
		return BackpackArchive{}, err
	}
	archive := BackpackArchive{Currencies: bag.Currencies, Items: bag.Items, Equipment: bag.Equipment, Mail: []Mail{}}
	var before int64
	rows := len(bag.Currencies) + len(bag.Items) + len(bag.Equipment)
	for {
		page, err := ReadMail(ctx, query, character, before)
		if err != nil {
			return BackpackArchive{}, err
		}
		for _, message := range page {
			rows += 1 + len(message.Attachments)
		}
		if rows > 100_000 {
			return BackpackArchive{}, identity.ErrAccountExportTooLarge
		}
		archive.Mail = append(archive.Mail, page...)
		if len(page) < mailLimit {
			break
		}
		before = page[len(page)-1].ID
	}
	return archive, nil
}

func (archive BackpackArchive) Valid() bool {
	if archive.Currencies == nil || archive.Items == nil || archive.Equipment == nil || archive.Mail == nil {
		return false
	}
	for key, amount := range archive.Currencies {
		if !ValidCurrency(key) || amount == 0 {
			return false
		}
	}
	stock := make(map[string]bool, len(archive.Items))
	unique := make(map[string]bool)
	for _, item := range archive.Items {
		if !keys.Valid(item.Key, 64) || item.Quantity <= 0 || item.Quantity > StackLimit || stock[item.Key] {
			return false
		}
		switch item.Category {
		case Important:
			if item.Quantity != 1 {
				return false
			}
			unique[item.Key] = true
		case Material, Food:
			if item.Protected {
				return false
			}
		default:
			return false
		}
		stock[item.Key] = true
	}
	ids := make(map[string]bool, len(archive.Equipment))
	for _, gear := range archive.Equipment {
		if !keys.Valid(gear.Item, 64) || !keys.Valid(gear.ID, 64) || !gear.Category.equipment() || gear.Level < 1 ||
			gear.Level > 10000 || !validEquipmentData(gear.Data) || ids[gear.ID] {
			return false
		}
		ids[gear.ID] = true
	}
	mailIDs := make(map[int64]bool, len(archive.Mail))
	for _, message := range archive.Mail {
		if message.ID <= 0 || mailIDs[message.ID] || message.SentAt.IsZero() || !validLedgerKey(message.Source, 16) || len(message.Attachments) > 192 {
			return false
		}
		mailIDs[message.ID] = true
		seen := make(map[[2]string]bool, len(message.Attachments))
		for _, line := range message.Attachments {
			key := [2]string{string(line.Category), line.Key}
			if !keys.Valid(line.Key, 64) || line.Quantity == 0 || seen[key] {
				return false
			}
			seen[key] = true
			switch line.Category {
			case Currency:
				if line.ExpiresAt != nil {
					return false
				}
			case Important:
				if line.Quantity != 1 || line.ExpiresAt != nil || unique[line.Key] {
					return false
				}
				unique[line.Key] = true
			case LightCone, Relic, Material, Food:
				if line.Quantity > MaxWalletBalance || line.ExpiresAt == nil || !line.ExpiresAt.Equal(message.SentAt.Add(attachmentLifetime)) {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

// RestoreBackpack replaces the account snapshot under the existing import transaction.
func (w Writer) RestoreBackpack(ctx context.Context, archive BackpackArchive) error {
	if w.tx == nil || !w.shared || !archive.Valid() {
		return ErrInvalid
	}
	rules, err := w.inventoryRules(ctx)
	if err != nil {
		return err
	}
	items := make(map[string]int64, len(archive.Items))
	categories := make(map[string]Category, len(archive.Items))
	for _, item := range archive.Items {
		if rules.Definition(item.Key).Category != item.Category {
			return ErrInvalid
		}
		items[item.Key] = item.Quantity
		categories[item.Key] = item.Category
	}
	for _, item := range archive.Equipment {
		if definition, found := rules.Items[item.Item]; found && definition.Category != item.Category {
			return ErrInvalid
		}
	}
	before, err := ReadWallet(ctx, w.tx, w.character)
	if err != nil {
		return err
	}
	after := make(WalletBalances, len(before)+len(archive.Currencies))
	for key := range before {
		after[key] = archive.Currencies[key]
	}
	for key, amount := range archive.Currencies {
		after[key] = amount
	}
	const source = "account-import"
	receipt := rand.Text()
	if err := w.writeExactWallet(ctx, source, receipt+"/wallet", before, after, ItemStack{}); err != nil {
		return err
	}
	if err := w.replaceItems(ctx, source, receipt, items, categories); err != nil {
		return err
	}
	if err := w.restoreEquipment(ctx, source, receipt, archive.Equipment); err != nil {
		return err
	}
	if _, err := w.tx.ExecContext(ctx, `DELETE FROM asset_mail WHERE character_id=$1`, w.character); err != nil {
		return err
	}
	for _, message := range slices.Backward(archive.Mail) {
		var id int64
		if err := w.tx.QueryRowContext(ctx, `INSERT INTO asset_mail (character_id,source,created_at) VALUES ($1,$2,$3) RETURNING id`,
			w.character, message.Source, message.SentAt).Scan(&id); err != nil {
			return err
		}
		for _, line := range message.Attachments {
			if line.Category != Currency && rules.Definition(line.Key).Category != line.Category {
				return ErrInvalid
			}
			if _, err := w.tx.ExecContext(ctx, `INSERT INTO asset_mail_lines (mail_id,category,asset_key,quantity,expires_at)
				VALUES ($1,$2,$3,$4::text::numeric,$5)`, id, line.Category, line.Key, strconv.FormatUint(line.Quantity, 10), line.ExpiresAt); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w Writer) restoreEquipment(ctx context.Context, source, receipt string, items []Equipment) error {
	old, err := ReadEquipment(ctx, w.tx, w.character, nil)
	if err != nil {
		return err
	}
	changes := make(map[string]int64)
	for _, item := range old {
		changes[item.Item]--
	}
	if _, err := w.tx.ExecContext(ctx, `DELETE FROM asset_equipment WHERE character_id=$1`, w.character); err != nil {
		return err
	}
	ids, keys, categories, levels := make([]string, 0, len(items)), make([]string, 0, len(items)), make([]string, 0, len(items)), make([]int, 0, len(items))
	locks, data := make([]bool, 0, len(items)), make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
		keys = append(keys, item.Item)
		categories = append(categories, string(item.Category))
		levels = append(levels, item.Level)
		locks = append(locks, item.Locked)
		data = append(data, string(item.Data))
		changes[item.Item]++
	}
	if len(ids) > 0 {
		if _, err := w.tx.ExecContext(ctx, `INSERT INTO asset_equipment (character_id,id,item_key,category,level,locked,data)
			SELECT $1,id,item,category,level,locked,data::jsonb
			FROM unnest($2::varchar[],$3::varchar[],$4::varchar[],$5::integer[],$6::boolean[],$7::text[]) AS stock(id,item,category,level,locked,data)`,
			w.character, ids, keys, categories, levels, locks, data); err != nil {
			return err
		}
	}
	for key, delta := range changes {
		if delta != 0 {
			if err := recordItemChange(ctx, w.tx, w.character, source, fmt.Sprintf("%s/gear/%s", receipt, key), ItemStack{Key: key, Quantity: delta}); err != nil {
				return err
			}
		}
	}
	return nil
}
