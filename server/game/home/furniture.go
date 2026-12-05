package home

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

const furnitureInteractionRange = 1800

var (
	errHomeFull             = &httpapi.HTTPError{Status: http.StatusConflict, Code: "home_full", Message: "the home's furniture limit has been reached"}
	errFurnitureUnavailable = &httpapi.HTTPError{Status: http.StatusConflict, Code: "furniture_unavailable", Message: "the furniture is not in the backpack"}
)

type Placement struct {
	ID       string            `json:"id"`
	Item     string            `json:"item"`
	Position exploration.Point `json:"position"`
	Heading  int               `json:"heading"`
}

type FurnitureView struct {
	Placement
	Reclaimable bool `json:"reclaimable"`
}

type Decorations struct {
	CanEdit   bool            `json:"can_edit"`
	Furniture []FurnitureView `json:"furniture"`
}

type Receipt struct {
	ID        string    `json:"id"`
	Operation string    `json:"operation"`
	Furniture Placement `json:"furniture"`
}

type Edit struct {
	Character string             `json:"character_id"`
	Operation string             `json:"operation"`
	ID        string             `json:"furniture_id,omitempty"`
	Item      string             `json:"item,omitempty"`
	Position  *exploration.Point `json:"position,omitempty"`
	Heading   int                `json:"heading,omitempty"`
}

func (r Edit) Valid() bool {
	if !keys.Valid(r.Character, 64) {
		return false
	}
	switch r.Operation {
	case "place":
		return r.ID == "" && keys.Valid(r.Item, 64) && r.Position != nil && r.Heading >= 0 && r.Heading < 360
	case "reclaim":
		return keys.Valid(r.ID, 64) && r.Item == "" && r.Position == nil && r.Heading == 0
	default:
		return false
	}
}

func ReadDecorations(ctx context.Context, db *sql.DB, world string, layout *exploration.Layout, actor netcode.ActorState, profile characters.Profile) (*Decorations, error) {
	decorations := &Decorations{Furniture: make([]FurnitureView, 0)}
	var err error
	if layout.Furnishing != nil {
		decorations.CanEdit, err = worlds.ReadMapEditPermission(ctx, db, world, profile.AccountID, layout.Key)
		if err != nil {
			return nil, err
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT f.id,f.item_key,f.x,f.z,f.heading,
		CASE WHEN f.visit_handle IS NULL THEN w.owner_id=$3 ELSE m.character_id=$4 END
		FROM home_furniture f JOIN world_states w ON w.id=f.world_id
		LEFT JOIN personal_world_memberships m ON m.visit_handle=f.visit_handle
		WHERE f.world_id=$1 AND f.map_key=$2 ORDER BY f.id`, world, layout.Key, profile.AccountID, profile.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grid := layout.InterestGrid()
	for rows.Next() {
		var item FurnitureView
		if err := rows.Scan(&item.ID, &item.Item, &item.Position.X, &item.Position.Z, &item.Heading, &item.Reclaimable); err != nil {
			return nil, err
		}
		if grid.InView(actor, 0, item.Position.X, item.Position.Z) {
			decorations.Furniture = append(decorations.Furniture, item)
		}
	}
	return decorations, rows.Err()
}

func previousFurnitureAction(ctx context.Context, tx *sql.Tx, world, mapKey, character, key string, input []byte) (Receipt, error) {
	var result Receipt
	var same bool
	piece := &result.Furniture
	err := tx.QueryRowContext(ctx, `SELECT id,operation,furniture_id,item_key,x,z,heading,
		map_key=$4 AND request_data=$5::jsonb FROM home_furniture_actions
		WHERE world_id=$1 AND character_id=$2 AND request_id=$3`, world, character, key, mapKey, string(input)).
		Scan(&result.ID, &result.Operation, &piece.ID, &piece.Item, &piece.Position.X, &piece.Position.Z, &piece.Heading, &same)
	if postgres.IsMissing(err) {
		return Receipt{}, nil
	}
	if err == nil && !same {
		return Receipt{}, postgres.ErrConflict
	}
	return result, err
}

func placeHomeFurniture(ctx context.Context, tx *sql.Tx, world worlds.Snapshot, layout *exploration.Layout, actor netcode.ActorState, present bool,
	access worlds.MemberAccess, backpack string, input Edit) (Receipt, error) {
	if !access.CanEdit {
		return Receipt{}, identity.ErrForbidden
	}
	if layout.FurnitureName(input.Item) == "" {
		return Receipt{}, postgres.ErrNotFound
	}
	if err := checkFurnitureReach(ctx, tx, world.ID, layout, actor, present, *input.Position); err != nil {
		return Receipt{}, err
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM home_furniture WHERE world_id=$1 AND map_key=$2`, world.ID, layout.Key).Scan(&count)
	if err != nil {
		return Receipt{}, err
	}
	if count >= layout.Furnishing.Capacity {
		return Receipt{}, errHomeFull
	}
	writer, err := assets.LockCharacterTx(ctx, tx, backpack)
	if err != nil {
		return Receipt{}, err
	}
	result := Receipt{ID: rand.Text(), Operation: input.Operation, Furniture: Placement{
		ID: rand.Text(), Item: input.Item, Position: *input.Position, Heading: input.Heading}}
	spent, err := writer.Spend(ctx, assets.GoldCurrency, "home_furniture", result.ID, nil, assets.ItemStack{Key: input.Item, Quantity: 1})
	if err != nil {
		return Receipt{}, err
	}
	if !spent {
		return Receipt{}, errFurnitureUnavailable
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO home_furniture(world_id,map_key,id,item_key,x,z,heading,visit_handle)
		VALUES($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''))`, world.ID, layout.Key, result.Furniture.ID,
		input.Item, input.Position.X, input.Position.Z, input.Heading, access.VisitHandle)
	if postgres.SQLState(err) == "23505" {
		return Receipt{}, postgres.ErrConflict
	}
	return result, err
}

func reclaimHomeFurniture(ctx context.Context, tx *sql.Tx, world worlds.Snapshot, layout *exploration.Layout, actor netcode.ActorState, present bool,
	access worlds.MemberAccess, backpack, id string) (Receipt, error) {
	result := Receipt{ID: rand.Text(), Operation: "reclaim", Furniture: Placement{ID: id}}
	piece := &result.Furniture
	var holder sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT item_key,x,z,heading,visit_handle FROM home_furniture
		WHERE world_id=$1 AND map_key=$2 AND id=$3 FOR UPDATE`, world.ID, layout.Key, id).
		Scan(&piece.Item, &piece.Position.X, &piece.Position.Z, &piece.Heading, &holder)
	if postgres.IsMissing(err) {
		return Receipt{}, postgres.ErrNotFound
	}
	if err != nil {
		return Receipt{}, err
	}
	if holder.String != access.VisitHandle {
		return Receipt{}, identity.ErrForbidden
	}
	if err := checkFurnitureReach(ctx, tx, world.ID, layout, actor, present, piece.Position); err != nil {
		return Receipt{}, err
	}
	writer, err := assets.LockCharacterTx(ctx, tx, backpack)
	if err != nil {
		return Receipt{}, err
	}
	if err := writer.CreditReward(ctx, assets.GoldCurrency, "home_furniture", result.ID, nil, assets.ItemStack{Key: piece.Item, Quantity: 1}); err != nil {
		return Receipt{}, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM home_furniture WHERE world_id=$1 AND map_key=$2 AND id=$3`, world.ID, layout.Key, id)
	return result, err
}

func checkFurnitureReach(ctx context.Context, db worlds.StateReader, world string, layout *exploration.Layout, actor netcode.ActorState, present bool, position exploration.Point) error {
	if !present || !layout.CanInteractAt(actor, spatial.Point{X: position.X, Z: position.Z}, furnitureInteractionRange) {
		return exploration.ErrInteractionOutOfRange
	}
	catalog, err := layout.CollisionCatalog()
	if err != nil {
		return err
	}
	var opened map[string]bool
	if catalog.HasPuzzleDoors() {
		opened, err = exploration.ReadOpenMechanisms(ctx, db, world, layout.Key)
		if err != nil {
			return err
		}
	}
	if !catalog.InteractionSegmentClear(exploration.Point{X: actor.X, Z: actor.Z}, position, opened) {
		return exploration.ErrInteractionOutOfRange
	}
	return nil
}

func ApplyEditTx(ctx context.Context, tx *sql.Tx, world worlds.Snapshot, layout *exploration.Layout, actor netcode.ActorState, present bool,
	access worlds.MemberAccess, key string, input Edit) (Receipt, error) {
	encoded, err := json.Marshal(input)
	if err != nil {
		return Receipt{}, err
	}
	owner, _, err := assets.InventoryOwner(ctx, tx, input.Character)
	if err != nil {
		return Receipt{}, err
	}
	result, err := previousFurnitureAction(ctx, tx, world.ID, layout.Key, owner, key, encoded)
	if err != nil || result.ID != "" {
		return result, err
	}
	if input.Operation == "place" {
		result, err = placeHomeFurniture(ctx, tx, world, layout, actor, present, access, owner, input)
	} else {
		result, err = reclaimHomeFurniture(ctx, tx, world, layout, actor, present, access, owner, input.ID)
	}
	if err != nil {
		return Receipt{}, err
	}
	furniture := result.Furniture
	_, err = tx.ExecContext(ctx, `INSERT INTO home_furniture_actions
		(id,world_id,map_key,character_id,request_id,operation,request_data,item_key,furniture_id,x,z,heading)
		VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,$8,$9,$10,$11,$12)`,
		result.ID, world.ID, layout.Key, owner, key, input.Operation, string(encoded),
		furniture.Item, furniture.ID, furniture.Position.X, furniture.Position.Z, furniture.Heading)
	return result, err
}
