package assets

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

var (
	ErrInventoryLimit  = errors.New("inventory capacity reached")
	ErrProtectedItem   = errors.New("item is protected from destruction")
	ErrEquipmentLocked = errors.New("equipment is locked")
)

type Stock struct {
	ItemStack
	Category  Category `json:"category"`
	Protected bool     `json:"protected"`
}

type Equipment struct {
	ID       string          `json:"id"`
	Item     string          `json:"item"`
	Category Category        `json:"category"`
	Level    int             `json:"level"`
	Locked   bool            `json:"locked"`
	Data     json.RawMessage `json:"data,omitempty"`
}

func validEquipmentData(data json.RawMessage) bool {
	value := bytes.TrimSpace(data)
	return len(value) > 0 && len(value) <= 32*1024 && value[0] == '{' && json.Valid(value)
}

type CategoryUse struct {
	Used  int `json:"used"`
	Limit int `json:"limit"`
}

type Backpack struct {
	Currencies WalletBalances           `json:"currencies"`
	Items      []Stock                  `json:"items"`
	Equipment  []Equipment              `json:"equipment"`
	Categories map[Category]CategoryUse `json:"categories"`
}

// ReadItems returns the character's nonempty item stacks in key order.
func ReadItems(ctx context.Context, query assetReader, character string) ([]ItemStack, error) {
	rows, err := query.QueryContext(ctx, `SELECT item_key, quantity FROM item_stacks
		WHERE character_id = $1 AND quantity > 0 ORDER BY item_key`, character)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]ItemStack, 0)
	for rows.Next() {
		var stack ItemStack
		if err := rows.Scan(&stack.Key, &stack.Quantity); err != nil {
			return nil, err
		}
		items = append(items, stack)
	}
	return items, rows.Err()
}

// StockQuantity reads this writer's locked stock. Equipment and pending mail
// are held separately.
func (w Writer) StockQuantity(ctx context.Context, key string) (int64, error) {
	if w.tx == nil || !keys.Valid(key, 64) {
		return 0, ErrInvalid
	}
	var quantity int64
	err := w.tx.QueryRowContext(ctx, `SELECT quantity FROM item_stacks WHERE character_id=$1 AND item_key=$2`,
		w.character, key).Scan(&quantity)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return quantity, err
}

// ReadItemQuantity treats a missing stack as zero.
func ReadItemQuantity(ctx context.Context, query interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, character, key string) (int64, error) {
	var quantity int64
	err := query.QueryRowContext(ctx, `SELECT quantity FROM item_stacks WHERE character_id = $1 AND item_key = $2`, character, key).Scan(&quantity)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return quantity, err
}

func (w Writer) addStock(ctx context.Context, item ItemStack, category Category) error {
	if category.equipment() {
		ids := make([]string, item.Quantity)
		for i := range ids {
			ids[i] = rand.Text()
		}
		return w.insertEquipment(ctx, item.Key, category, ids, nil)
	}
	_, err := w.tx.ExecContext(ctx, `INSERT INTO item_stacks (character_id,item_key,quantity,category) VALUES ($1,$2,$3,$4)
		ON CONFLICT (character_id,item_key) DO UPDATE SET quantity=item_stacks.quantity+EXCLUDED.quantity, category=EXCLUDED.category`, w.character, item.Key, item.Quantity, category)
	var failure interface{ SQLState() string }
	if errors.As(err, &failure) && failure.SQLState() == "23514" {
		return fmt.Errorf("%w: %w", ErrInventoryLimit, err)
	}
	return err
}

func (w Writer) inventoryRules(ctx context.Context) (InventoryRules, error) {
	if !w.shared {
		return InventoryRules{}, nil
	}
	return readInventoryRules(ctx, w.tx, true)
}

type itemCapacity struct {
	quantity  int64
	needsSlot bool
	duplicate bool
}

// openSlots can include capacity already reserved for other lines of a reward.
func (w Writer) itemSpace(ctx context.Context, rules InventoryRules, key string, fromMail int64, openSlots map[Category]int64) (itemCapacity, error) {
	category := rules.Definition(key).Category
	var quantity int64
	if !category.equipment() {
		var err error
		quantity, err = ReadItemQuantity(ctx, w.tx, w.character, key)
		if err != nil {
			return itemCapacity{}, err
		}
	}
	if !w.shared {
		return itemCapacity{quantity: MaxWalletBalance - quantity}, nil
	}
	if category == Important {
		var reserved bool
		err := w.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM asset_mail_lines l JOIN asset_mail m ON m.id=l.mail_id
			WHERE m.character_id=$1 AND l.category='important' AND l.asset_key=$2 AND m.id<>$3
			AND (m.expires_at IS NULL OR m.expires_at>statement_timestamp()))`, w.character, key, fromMail).Scan(&reserved)
		if err != nil || quantity > 0 || reserved {
			return itemCapacity{duplicate: quantity > 0 || reserved}, err
		}
	}
	if quantity > 0 {
		return itemCapacity{quantity: max(0, StackLimit-quantity)}, nil
	}
	slots, counted := openSlots[category]
	if !counted {
		used, err := countCategory(ctx, w.tx, w.character, category)
		if err != nil {
			return itemCapacity{}, err
		}
		slots = int64(rules.Limits[category] - used)
		if openSlots != nil {
			openSlots[category] = slots
		}
	}
	if slots <= 0 {
		return itemCapacity{}, nil
	}
	switch {
	case category.equipment():
		return itemCapacity{quantity: slots, needsSlot: true}, nil
	case category == Important:
		return itemCapacity{quantity: 1, needsSlot: true}, nil
	default:
		return itemCapacity{quantity: StackLimit, needsSlot: true}, nil
	}
}

func countCategory(ctx context.Context, query inventoryReader, character string, category Category) (int, error) {
	statement := `SELECT count(*) FROM item_stacks WHERE character_id=$1 AND category=$2 AND quantity>0`
	if category.equipment() {
		statement = `SELECT count(*) FROM asset_equipment WHERE character_id=$1 AND category=$2`
	}
	var count int
	err := query.QueryRowContext(ctx, statement, character, category).Scan(&count)
	return count, err
}

func (w Writer) addWholeItem(ctx context.Context, item ItemStack) error {
	rules, err := w.inventoryRules(ctx)
	if err != nil {
		return err
	}
	definition := rules.Definition(item.Key)
	if definition.GrantDisabled {
		return ErrInvalid
	}
	space, err := w.itemSpace(ctx, rules, item.Key, 0, nil)
	if err != nil {
		return err
	}
	if item.Quantity > space.quantity {
		return ErrInventoryLimit
	}
	return w.addStock(ctx, item, definition.Category)
}

func ReadEquipment(ctx context.Context, query inventoryOwnerReader, character string, instances []string) ([]Equipment, error) {
	var raw []byte
	err := query.QueryRowContext(ctx, `SELECT COALESCE(json_agg(json_build_object(
		'id',id,'item',item_key,'category',category,'level',level,'locked',locked,'data',data) ORDER BY id),'[]')
		FROM asset_equipment WHERE character_id=$1 AND ($2::varchar[] IS NULL OR id=ANY($2))`, character, instances).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var result []Equipment
	err = json.Unmarshal(raw, &result)
	return result, err
}

func ReadBackpack(ctx context.Context, query inventoryReader, character string) (Backpack, error) {
	rules, err := readInventoryRules(ctx, query, false)
	if err != nil {
		return Backpack{}, err
	}
	wallet, err := ReadWallet(ctx, query, character)
	if err != nil {
		return Backpack{}, err
	}
	stacks, err := ReadItems(ctx, query, character)
	if err != nil {
		return Backpack{}, err
	}
	equipment, err := ReadEquipment(ctx, query, character, nil)
	if err != nil {
		return Backpack{}, err
	}
	bag := Backpack{Currencies: wallet, Equipment: equipment, Items: make([]Stock, 0, len(stacks)), Categories: make(map[Category]CategoryUse, len(rules.Limits))}
	for category, limit := range rules.Limits {
		bag.Categories[category] = CategoryUse{Limit: limit}
	}
	for _, item := range stacks {
		definition := rules.Definition(item.Key)
		bag.Items = append(bag.Items, Stock{ItemStack: item, Category: definition.Category, Protected: definition.Protected})
		use := bag.Categories[definition.Category]
		use.Used++
		bag.Categories[definition.Category] = use
	}
	for _, item := range equipment {
		use := bag.Categories[item.Category]
		use.Used++
		bag.Categories[item.Category] = use
	}
	return bag, nil
}

func (w Writer) Equipment(ctx context.Context, id string) (Equipment, error) {
	var item Equipment
	err := w.tx.QueryRowContext(ctx, `SELECT id,item_key,category,level,locked,data FROM asset_equipment WHERE character_id=$1 AND id=$2`,
		w.character, id).Scan(&item.ID, &item.Item, &item.Category, &item.Level, &item.Locked, &item.Data)
	if errors.Is(err, sql.ErrNoRows) {
		err = postgres.ErrNotFound
	}
	return item, err
}

func (w Writer) insertEquipment(ctx context.Context, key string, category Category, ids []string, data json.RawMessage) error {
	_, err := w.tx.ExecContext(ctx, `INSERT INTO asset_equipment (character_id,id,item_key,category,data)
		SELECT $1,id,$2::text,$3,COALESCE($5::jsonb,(SELECT items->$2::text->'equipment_data' FROM asset_inventory_settings),'{}'::jsonb)
		FROM unnest($4::varchar[]) id`, w.character, key, category, ids, data)
	return err
}

// CraftEquipment records the newly created stock instance; recipes and their costs belong to gameplay.
func (w Writer) CraftEquipment(ctx context.Context, key, receipt string, definition ItemDefinition) (Equipment, error) {
	if w.tx == nil || !keys.Valid(key, 64) || !validReceipt("craft", receipt) || !definition.Category.equipment() ||
		len(definition.EquipmentData) > 0 && !validEquipmentData(definition.EquipmentData) {
		return Equipment{}, ErrInvalid
	}
	rules, err := w.inventoryRules(ctx)
	if err != nil {
		return Equipment{}, err
	}
	category := definition.Category
	if registered, defined := rules.Items[key]; defined && (registered.GrantDisabled || registered.Category != category) {
		return Equipment{}, ErrInvalid
	}
	if w.shared {
		used, err := countCategory(ctx, w.tx, w.character, category)
		if err != nil {
			return Equipment{}, err
		}
		if used >= rules.Limits[category] {
			return Equipment{}, ErrInventoryLimit
		}
	}
	id := rand.Text()
	if err := w.insertEquipment(ctx, key, category, []string{id}, definition.EquipmentData); err != nil {
		return Equipment{}, err
	}
	if err := recordItemChange(ctx, w.tx, w.character, "craft", receipt, ItemStack{Key: key, Quantity: 1}); err != nil {
		return Equipment{}, err
	}
	return w.Equipment(ctx, id)
}

// SaveEquipment replaces the mutable state of one owned instance under the
// backpack lock. The game checks its level, promotion and upgrade rules.
func (w Writer) SaveEquipment(ctx context.Context, item Equipment) error {
	if w.tx == nil || !keys.Valid(item.ID, 64) || item.Level < 1 || item.Level > 10000 || !validEquipmentData(item.Data) {
		return ErrInvalid
	}
	result, err := w.tx.ExecContext(ctx, `UPDATE asset_equipment SET level=$3,locked=$4,data=$5::jsonb WHERE character_id=$1 AND id=$2`,
		w.character, item.ID, item.Level, item.Locked, item.Data)
	return postgres.ChangedRevision(result, err)
}

func (w Writer) DestroyEquipment(ctx context.Context, id, receipt string) (bool, error) {
	const source = "destroy"
	if w.tx == nil || !keys.Valid(id, 64) || !validReceipt(source, receipt) {
		return false, ErrInvalid
	}
	var result ItemStack
	if found, err := w.readDelivery(ctx, source, receipt, id, &result); err != nil || found {
		return false, err
	}
	item, err := w.Equipment(ctx, id)
	if err != nil {
		return false, err
	}
	if item.Locked {
		return false, ErrEquipmentLocked
	}
	if _, err := w.tx.ExecContext(ctx, `DELETE FROM asset_equipment WHERE character_id=$1 AND id=$2`, w.character, id); err != nil {
		return false, err
	}
	result = ItemStack{Key: item.Item, Quantity: -1}
	if err := recordItemChange(ctx, w.tx, w.character, source, receipt, result); err != nil {
		return false, err
	}
	err = w.recordDelivery(ctx, source, receipt, id, result)
	return err == nil, err
}

func (w Writer) DestroyStack(ctx context.Context, receipt string, item ItemStack) (bool, error) {
	if w.tx == nil || !w.shared || !keys.Valid(item.Key, 64) || item.Quantity <= 0 || item.Quantity > math.MaxInt32 || !validReceipt("destroy", receipt) {
		return false, ErrInvalid
	}
	var replay bool
	previous, err := w.readDelivery(ctx, "destroy", receipt, item, &replay)
	if err != nil || previous {
		return replay, err
	}
	rules, err := w.inventoryRules(ctx)
	if err != nil {
		return false, err
	}
	if rules.Definition(item.Key).Protected {
		return false, ErrProtectedItem
	}
	spent, err := w.Spend(ctx, GoldCurrency, "destroy", receipt, nil, item)
	if err != nil || !spent {
		return spent, err
	}
	err = w.recordDelivery(ctx, "destroy", receipt, item, true)
	return err == nil, err
}

func debitItem(ctx context.Context, tx *sql.Tx, character string, item ItemStack) (bool, error) {
	if item.Quantity <= 0 {
		return false, ErrInvalid
	}
	result, err := tx.ExecContext(ctx, `UPDATE item_stacks SET quantity = quantity - $3
		WHERE character_id = $1 AND item_key = $2 AND quantity >= $3`, character, item.Key, item.Quantity)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}
