package assets

import (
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
	ErrInventoryLimit = errors.New("inventory capacity reached")
	ErrProtectedItem  = errors.New("item is protected from destruction")
)

type Stock struct {
	ItemStack
	Category  Category `json:"category"`
	Protected bool     `json:"protected"`
}

type Equipment struct {
	ID       string   `json:"id"`
	Item     string   `json:"item"`
	Category Category `json:"category"`
	Level    int      `json:"level"`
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
		_, err := w.tx.ExecContext(ctx, `INSERT INTO asset_equipment (character_id,id,item_key,category)
			SELECT $1,id,$2,$3 FROM unnest($4::varchar[]) id`, w.character, item.Key, category, ids)
		return err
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

// itemSpace also reports whether a unique item is already held or reserved in mail.
func (w Writer) itemSpace(ctx context.Context, rules InventoryRules, key string, fromMail int64) (int64, bool, error) {
	category := rules.Definition(key).Category
	var quantity int64
	if !category.equipment() {
		var err error
		quantity, err = ReadItemQuantity(ctx, w.tx, w.character, key)
		if err != nil {
			return 0, false, err
		}
	}
	if !w.shared {
		return MaxWalletBalance - quantity, false, nil
	}
	if category == Important {
		var reserved bool
		err := w.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM asset_mail_lines l JOIN asset_mail m ON m.id=l.mail_id
			WHERE m.character_id=$1 AND l.category='important' AND l.asset_key=$2 AND m.id<>$3)`, w.character, key, fromMail).Scan(&reserved)
		if err != nil || quantity > 0 || reserved {
			return 0, quantity > 0 || reserved, err
		}
	}
	if quantity > 0 {
		return max(0, StackLimit-quantity), false, nil
	}
	used, err := countCategory(ctx, w.tx, w.character, category)
	if err != nil || used >= rules.Limits[category] {
		return 0, false, err
	}
	switch {
	case category.equipment():
		return int64(rules.Limits[category] - used), false, nil
	case category == Important:
		return 1, false, nil
	default:
		return StackLimit, false, nil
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
	space, _, err := w.itemSpace(ctx, rules, item.Key, 0)
	if err != nil {
		return err
	}
	if item.Quantity > space {
		return ErrInventoryLimit
	}
	return w.addStock(ctx, item, rules.Definition(item.Key).Category)
}

func ReadEquipment(ctx context.Context, query inventoryOwnerReader, character string, instances []string) ([]Equipment, error) {
	var raw []byte
	err := query.QueryRowContext(ctx, `SELECT COALESCE(json_agg(json_build_object('id',id,'item',item_key,'category',category,'level',level) ORDER BY id),'[]')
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
	err := w.tx.QueryRowContext(ctx, `SELECT id,item_key,category,level FROM asset_equipment WHERE character_id=$1 AND id=$2`,
		w.character, id).Scan(&item.ID, &item.Item, &item.Category, &item.Level)
	if errors.Is(err, sql.ErrNoRows) {
		err = postgres.ErrNotFound
	}
	return item, err
}

// CraftEquipment records the newly created stock instance; recipes and their costs belong to gameplay.
func (w Writer) CraftEquipment(ctx context.Context, key, receipt string) (Equipment, error) {
	if w.tx == nil || !keys.Valid(key, 64) || !validReceipt("craft", receipt) {
		return Equipment{}, ErrInvalid
	}
	rules, err := w.inventoryRules(ctx)
	if err != nil {
		return Equipment{}, err
	}
	category := rules.Definition(key).Category
	if definition, defined := rules.Items[key]; defined && !definition.Category.equipment() {
		return Equipment{}, ErrInvalid
	}
	if !category.equipment() {
		category = Relic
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
	item := Equipment{ID: rand.Text(), Item: key, Category: category, Level: 1}
	if _, err := w.tx.ExecContext(ctx, `INSERT INTO asset_equipment (character_id,id,item_key,category) VALUES ($1,$2,$3,$4)`,
		w.character, item.ID, key, category); err != nil {
		return Equipment{}, err
	}
	err = recordItemChange(ctx, w.tx, w.character, "craft", receipt, ItemStack{Key: key, Quantity: 1})
	return item, err
}

func (w Writer) UpgradeEquipment(ctx context.Context, id string, maximum int) error {
	if w.tx == nil || !keys.Valid(id, 64) || maximum < 2 || maximum > 10000 {
		return ErrInvalid
	}
	result, err := w.tx.ExecContext(ctx, `UPDATE asset_equipment SET level=level+1 WHERE character_id=$1 AND id=$2 AND level<$3`, w.character, id, maximum)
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
	var key string
	err := w.tx.QueryRowContext(ctx, `DELETE FROM asset_equipment WHERE character_id=$1 AND id=$2 RETURNING item_key`, w.character, id).Scan(&key)
	if postgres.IsMissing(err) {
		return false, postgres.ErrNotFound
	}
	if err != nil {
		return false, err
	}
	result = ItemStack{Key: key, Quantity: -1}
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
