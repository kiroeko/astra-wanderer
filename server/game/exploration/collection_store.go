package exploration

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

var ErrCollectionUnavailable = &httpapi.HTTPError{
	Status: http.StatusConflict, Code: "collection_unavailable",
	Message: "collection generation is unavailable",
}

var ErrCollectionLocked = &httpapi.HTTPError{
	Status: http.StatusConflict, Code: "collection_locked",
	Message: "the world requirements for this collection are not yet met",
}

var ErrCollectionSkill = &httpapi.HTTPError{
	Status: http.StatusConflict, Code: "collection_exploration_skill_required",
	Message: "the currently controlled character needs the required exploration skill",
}

type CollectionNodeView struct {
	Key           string           `json:"key"`
	Name          string           `json:"name"`
	Kind          string           `json:"kind"`
	Position      Point            `json:"position"`
	Height        int32            `json:"height,omitempty"`
	Radius        int32            `json:"radius"`
	Generation    int64            `json:"generation"`
	Ready         bool             `json:"ready"`
	Locked        bool             `json:"locked"`
	RequiredSkill string           `json:"requires_exploration_skill,omitempty"`
	PreviewItem   assets.ItemStack `json:"preview_item"`
	AvailableAt   *time.Time       `json:"available_at,omitempty"`
}

type CollectionReceipt struct {
	ID          string              `json:"id"`
	Node        string              `json:"node"`
	Generation  int64               `json:"generation"`
	Item        assets.ItemStack    `json:"item"`
	Progress    ExplorationProgress `json:"progress"`
	AvailableAt *time.Time          `json:"available_at,omitempty"`
	Delivery    *assets.Delivery    `json:"delivery,omitempty"`
}

func CollectionTime(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	instant := value.Time.UTC()
	return &instant
}

// ClaimCollectionTx advances one site's generation. The award participates
// in the same transaction. A replay returns the old receipt and no event time.
func ClaimCollectionTx(ctx context.Context, tx *sql.Tx, scope LootScope, profile characters.Profile, node CollectionNode,
	generation int64, reachable bool, opened map[string]bool, hasSkill func() bool,
	progress func() (ExplorationProgress, error), award func(CollectionReceipt) (*assets.Delivery, error)) (CollectionReceipt, time.Time, error) {
	if generation < 1 {
		return CollectionReceipt{}, time.Time{}, postgres.ErrInvalid
	}
	if node.Kind == CollectionChest {
		var owner bool
		if err := tx.QueryRowContext(ctx, `SELECT owner_id=$2 FROM world_states WHERE id=$1`, scope.World, profile.AccountID).Scan(&owner); err != nil {
			return CollectionReceipt{}, time.Time{}, err
		}
		if !owner {
			return CollectionReceipt{}, time.Time{}, identity.ErrForbidden
		}
	}
	character := profile.ID
	const nodeReceipt = ` WHERE world_id = $1 AND map_key = $2 AND character_id = $3 AND node_key = $4`
	args := []any{scope.World, scope.Map, character, node.Key}
	receipt := CollectionReceipt{Node: node.Key, Generation: generation}
	var available sql.NullTime
	var deliveryJSON []byte
	err := tx.QueryRowContext(ctx, `SELECT id, item_key, quantity, level_after, experience_after, available_at,delivery
		FROM exploration_collection_receipts`+nodeReceipt+` AND generation = $5`, append(args, generation)...).
		Scan(&receipt.ID, &receipt.Item.Key, &receipt.Item.Quantity, &receipt.Progress.Level, &receipt.Progress.Experience, &available, &deliveryJSON)
	if !postgres.IsMissing(err) {
		receipt.AvailableAt = CollectionTime(available)
		if err == nil && deliveryJSON != nil {
			err = json.Unmarshal(deliveryJSON, &receipt.Delivery)
		}
		return receipt, time.Time{}, err
	}
	if node.RequiresMechanism != "" && !opened[node.RequiresMechanism] {
		return CollectionReceipt{}, time.Time{}, ErrCollectionLocked
	}
	if node.RequiresGuard != "" {
		var defeated bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM exploration_guard_refreshes
			WHERE world_id=$1 AND map_key=$2 AND spawn_key=$3)`, scope.World, scope.Map, node.RequiresGuard).Scan(&defeated)
		if err != nil {
			return CollectionReceipt{}, time.Time{}, err
		}
		if !defeated {
			return CollectionReceipt{}, time.Time{}, ErrCollectionLocked
		}
	}
	if !hasSkill() {
		return CollectionReceipt{}, time.Time{}, ErrCollectionSkill
	}
	if !reachable {
		return CollectionReceipt{}, time.Time{}, ErrInteractionOutOfRange
	}
	// Competing characters contend on the same site's generation. The state
	// advances only when its award and receipt also commit.
	var claimedAt time.Time
	err = tx.QueryRowContext(ctx, `INSERT INTO exploration_collection_states AS site
		(world_id,map_key,node_key,generation,available_at)
		SELECT $1::varchar,$2::varchar,$3::varchar,$4::bigint,
			CASE WHEN $5::integer>0 THEN statement_timestamp()+make_interval(secs => $5::integer) END
		WHERE $4=1 OR ($5>0 AND EXISTS (SELECT 1 FROM exploration_collection_states
			WHERE world_id=$1 AND map_key=$2 AND node_key=$3))
		ON CONFLICT (world_id,map_key,node_key) DO UPDATE SET
			generation=EXCLUDED.generation, available_at=EXCLUDED.available_at
		WHERE $5>0 AND site.generation=EXCLUDED.generation-1 AND site.available_at<=statement_timestamp()
		RETURNING statement_timestamp(), available_at`,
		scope.World, scope.Map, node.Key, generation, node.RespawnSeconds).Scan(&claimedAt, &available)
	if postgres.IsMissing(err) {
		return CollectionReceipt{}, time.Time{}, ErrCollectionUnavailable
	}
	if err != nil {
		return CollectionReceipt{}, time.Time{}, err
	}
	receipt.Progress, err = progress()
	if err != nil {
		return CollectionReceipt{}, time.Time{}, err
	}
	key := fmt.Sprintf("collection/%s/%s/%s/%s/%d", scope.World, scope.Map, character, node.Key, generation)
	digest := sha256.Sum256([]byte(key))
	receipt.ID = hex.EncodeToString(digest[:])
	receipt.Item = assets.ItemStack{Key: node.Reward.Item, Quantity: node.Reward.Quantity}
	receipt.Delivery, err = award(receipt)
	if err != nil {
		return CollectionReceipt{}, time.Time{}, err
	}
	if receipt.Delivery != nil {
		deliveryJSON, err = json.Marshal(receipt.Delivery)
		if err != nil {
			return CollectionReceipt{}, time.Time{}, err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO exploration_collection_receipts
		(world_id, map_key, character_id, node_key, generation, id, item_key, quantity, level_after, experience_after, claimed_at, available_at,delivery)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::jsonb)`, scope.World, scope.Map, character, node.Key, generation, receipt.ID,
		receipt.Item.Key, receipt.Item.Quantity, receipt.Progress.Level, receipt.Progress.Experience, claimedAt, available, deliveryJSON)
	receipt.AvailableAt = CollectionTime(available)
	if err != nil {
		return CollectionReceipt{}, time.Time{}, err
	}
	return receipt, claimedAt, nil
}
