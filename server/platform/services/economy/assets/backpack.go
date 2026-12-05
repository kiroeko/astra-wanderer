package assets

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

type Category string

const (
	LightCone  Category = "light_cone"
	Relic      Category = "relic"
	Important  Category = "important"
	Material   Category = "material"
	Food       Category = "food"
	Currency   Category = "currency"
	StackLimit          = 999
)

func (category Category) equipment() bool { return category == LightCone || category == Relic }

type ItemDefinition struct {
	Category      Category        `json:"category"`
	Protected     bool            `json:"protected,omitempty"`
	GrantDisabled bool            `json:"grant_disabled,omitempty"`
	Rarity        int             `json:"rarity,omitempty"`
	EquipmentData json.RawMessage `json:"equipment_data,omitempty"`
}

type InventoryRules struct {
	Limits        map[Category]int          `json:"limits"`
	Items         map[string]ItemDefinition `json:"items"`
	MailTemplates map[string]MailText       `json:"mail_templates,omitempty"`
}

func DefaultInventoryRules() InventoryRules {
	return InventoryRules{Limits: map[Category]int{LightCone: 3000, Relic: 5000, Important: 1000, Material: 5000, Food: 2000},
		Items: make(map[string]ItemDefinition), MailTemplates: make(map[string]MailText)}
}

func (input InventoryRules) Normalize() (InventoryRules, error) {
	rules := DefaultInventoryRules()
	for category, limit := range input.Limits {
		if rules.Limits[category] == 0 || limit <= 0 || limit > math.MaxInt32 {
			return InventoryRules{}, fmt.Errorf("invalid inventory limit for %q", category)
		}
		rules.Limits[category] = limit
	}
	for key, item := range input.Items {
		if !keys.Valid(key, 64) || rules.Limits[item.Category] == 0 || item.Protected && item.Category != Important ||
			item.Rarity < 0 || item.Rarity > 5 || item.Rarity != 0 && !item.Category.equipment() ||
			len(item.EquipmentData) != 0 && (!item.Category.equipment() || !validEquipmentData(item.EquipmentData)) {
			return InventoryRules{}, fmt.Errorf("invalid inventory item %q", key)
		}
		item.EquipmentData = append(json.RawMessage(nil), item.EquipmentData...)
		rules.Items[key] = item
	}
	for source, text := range input.MailTemplates {
		text = text.normalized()
		if !validLedgerKey(source, 16) || !text.valid() {
			return InventoryRules{}, fmt.Errorf("invalid mail template for %q", source)
		}
		rules.MailTemplates[source] = text
	}
	return rules, nil
}

func (r InventoryRules) Definition(key string) ItemDefinition {
	if item, found := r.Items[key]; found {
		return item
	}
	return ItemDefinition{Category: Material}
}

// ConfigureInventory installs the authored rules before the game accepts players.
func ConfigureInventory(ctx context.Context, db *sql.DB, input InventoryRules) error {
	rules, err := input.Normalize()
	if err != nil {
		return err
	}
	limits, err := json.Marshal(rules.Limits)
	if err != nil {
		return err
	}
	items, err := json.Marshal(rules.Items)
	if err != nil {
		return err
	}
	mailTemplates, err := json.Marshal(rules.MailTemplates)
	if err != nil {
		return err
	}
	_, err = postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		changed, err := tx.ExecContext(ctx, `INSERT INTO asset_inventory_settings (limits,items,mail_templates) VALUES ($1::jsonb,$2::jsonb,$3::jsonb)
			ON CONFLICT (singleton) DO UPDATE SET limits=EXCLUDED.limits, items=EXCLUDED.items, mail_templates=EXCLUDED.mail_templates
			WHERE (asset_inventory_settings.limits,asset_inventory_settings.items,asset_inventory_settings.mail_templates)
			IS DISTINCT FROM (EXCLUDED.limits,EXCLUDED.items,EXCLUDED.mail_templates)`, limits, items, mailTemplates)
		if err != nil {
			return struct{}{}, err
		}
		if count, err := changed.RowsAffected(); err != nil || count == 0 {
			return struct{}{}, err
		}
		var item string
		err = tx.QueryRowContext(ctx, `SELECT stock.item FROM (
			SELECT s.item_key AS item,s.category FROM item_stacks s JOIN asset_backpacks b USING(character_id) WHERE s.quantity>0
			UNION SELECT e.item_key,e.category FROM asset_equipment e JOIN asset_backpacks b USING(character_id)
			UNION SELECT l.asset_key,l.category FROM asset_mail_lines l JOIN asset_mail m ON m.id=l.mail_id
				WHERE l.category<>'currency' AND (m.expires_at IS NULL OR m.expires_at>statement_timestamp())
		) stock WHERE stock.category<>COALESCE($1::jsonb->stock.item->>'category','material') LIMIT 1`, items).Scan(&item)
		if errors.Is(err, sql.ErrNoRows) {
			return struct{}{}, nil
		}
		if err == nil {
			err = fmt.Errorf("inventory category of held or pending item %q cannot change", item)
		}
		return struct{}{}, err
	})
	return err
}

type inventoryOwnerReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type inventoryReader interface {
	assetReader
	inventoryOwnerReader
}

// BindBackpackTx gives an account one shared asset principal.
func BindBackpackTx(ctx context.Context, tx *sql.Tx, account, character string) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO asset_backpacks (account_id,character_id)
		SELECT account_id,id FROM characters WHERE account_id=$1 AND id=$2
		ON CONFLICT (account_id) DO UPDATE SET character_id=EXCLUDED.character_id
		WHERE asset_backpacks.character_id=EXCLUDED.character_id`, account, character)
	return postgres.ChangedRevision(result, err)
}

func AccountBackpack(ctx context.Context, query inventoryOwnerReader, account string) (string, error) {
	var character string
	err := query.QueryRowContext(ctx, `SELECT character_id FROM asset_backpacks WHERE account_id=$1`, account).Scan(&character)
	if postgres.IsMissing(err) {
		err = postgres.ErrNotFound
	}
	return character, err
}

// InventoryOwner resolves owned assets independently of the selected character.
func InventoryOwner(ctx context.Context, query inventoryOwnerReader, character string) (string, bool, error) {
	var owner string
	var shared bool
	err := query.QueryRowContext(ctx, `SELECT COALESCE(b.character_id,c.id), b.character_id IS NOT NULL
		FROM characters c LEFT JOIN asset_backpacks b ON b.account_id=c.account_id WHERE c.id=$1`, character).Scan(&owner, &shared)
	if errors.Is(err, sql.ErrNoRows) {
		err = postgres.ErrNotFound
	}
	return owner, shared, err
}

func readInventoryRules(ctx context.Context, query inventoryReader, lock bool) (InventoryRules, error) {
	statement := `SELECT limits,items,mail_templates FROM asset_inventory_settings WHERE singleton`
	if lock {
		statement += ` FOR SHARE`
	}
	var limits, items, mailTemplates []byte
	err := query.QueryRowContext(ctx, statement).Scan(&limits, &items, &mailTemplates)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultInventoryRules(), nil
	}
	if err != nil {
		return InventoryRules{}, err
	}
	var rules InventoryRules
	if err := json.Unmarshal(limits, &rules.Limits); err != nil {
		return InventoryRules{}, err
	}
	if err := json.Unmarshal(items, &rules.Items); err != nil {
		return InventoryRules{}, err
	}
	err = json.Unmarshal(mailTemplates, &rules.MailTemplates)
	return rules, err
}
