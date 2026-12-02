package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type farmOperation struct {
	Character string `json:"character_id"`
	Operation string `json:"operation"`
}

type FarmReceipt struct {
	ID        string            `json:"id"`
	Operation string            `json:"operation"`
	Plot      string            `json:"plot"`
	Revision  uint64            `json:"revision"`
	Reward    *assets.ItemStack `json:"reward,omitempty"`
}

const farmHarvestConfig = "farm-harvest"

// RegisterFarmConfig declares the live balance option consumed at harvest.
func RegisterFarmConfig(ctx context.Context, repository *configs.Repository) error {
	return repository.Register(ctx, configs.Definition{
		Key: farmHarvestConfig,
		Schema: json.RawMessage(`{
			"type": "object",
			"title": "农场采收奖励",
			"properties": {
				"turnip_quantity": {
					"title": "萝卜数量",
					"description": "每次成功采收发放的萝卜数量。",
					"type": "integer",
					"minimum": 1,
					"maximum": 20
				}
			},
			"required": ["turnip_quantity"],
			"additionalProperties": false
		}`),
		DefaultValue: json.RawMessage(`{"turnip_quantity":1}`),
	})
}

func (s *Service) RegisterFarmRoutes(a RoomRoutes) {
	a.ProtectRoom("POST /v1/rooms/{room}/farm/{plot}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		room, plot := r.PathValue("room"), r.PathValue("plot")
		var input farmOperation
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		receipt, err := s.farmAction(r.Context(), room, user, plot, r.Header.Get("Idempotency-Key"), input)
		return httpjson.OK(w, receipt, err)
	})
}

func (s *Service) farmAction(ctx context.Context, room string, caller identity.Identity, plot, request string, input farmOperation) (FarmReceipt, error) {
	if !keys.Valid(request, 96) || !keys.Valid(input.Character, 64) || !farm.ValidPlot(plot) ||
		input.Operation != "plant" && input.Operation != "harvest" {
		return FarmReceipt{}, postgres.ErrInvalid
	}
	var receipt FarmReceipt
	err := s.FarmWorld.UpdatePublicMemberWorld(ctx, room, caller, input.Character, farm.Mode, func(tx *sql.Tx, world worlds.Snapshot) (json.RawMessage, error) {
		previous, err := previousFarmAction(ctx, tx, world.ID, input.Character, request)
		if err != nil {
			return nil, err
		}
		if previous.ID != "" {
			if previous.Operation != input.Operation || previous.Plot != plot {
				return nil, postgres.ErrConflict
			}
			receipt = previous
			return nil, nil
		}
		var state json.RawMessage
		receipt, state, err = s.applyFarmAction(ctx, tx, world, caller.ID, plot, request, input)
		return state, err
	})
	if err != nil {
		return FarmReceipt{}, err
	}
	return receipt, nil
}

func previousFarmAction(ctx context.Context, tx *sql.Tx, world, character, request string) (FarmReceipt, error) {
	var receipt FarmReceipt
	var reward assets.ItemStack
	owner, _, err := assets.InventoryOwner(ctx, tx, character)
	if err != nil {
		return FarmReceipt{}, err
	}
	err = tx.QueryRowContext(ctx, `SELECT f.id, f.operation, f.plot, f.revision, COALESCE(l.item_key, ''), COALESCE(l.item_delta, 0)
		FROM farm_actions f LEFT JOIN asset_ledger l ON l.character_id = $4 AND l.source = 'farm' AND l.receipt_id = f.id
		WHERE f.world_id = $1 AND f.character_id = $2 AND f.request_id = $3`, world, character, request, owner).
		Scan(&receipt.ID, &receipt.Operation, &receipt.Plot, &receipt.Revision, &reward.Key, &reward.Quantity)
	if postgres.IsMissing(err) {
		return FarmReceipt{}, nil
	}
	if err == nil && reward.Key != "" {
		receipt.Reward = &reward
	}
	return receipt, err
}

// The public world mutation holds the character lock through the receipt and payout.
func (s *Service) applyFarmAction(ctx context.Context, tx *sql.Tx, world worlds.Snapshot, account, plot, request string, input farmOperation) (FarmReceipt, json.RawMessage, error) {
	state, err := farm.Load(world.Data)
	if err != nil {
		return FarmReceipt{}, nil, err
	}
	revision, err := world.NextRevision()
	if err != nil {
		return FarmReceipt{}, nil, worlds.StateError(err)
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&now); err != nil {
		return FarmReceipt{}, nil, err
	}
	crop, occupied := state.Plots[plot]
	receipt := FarmReceipt{ID: rand.Text(), Operation: input.Operation, Plot: plot, Revision: revision}
	if input.Operation == "plant" {
		if occupied {
			return FarmReceipt{}, nil, postgres.ErrConflict
		}
		state.Plots[plot] = farm.Crop{Planter: input.Character, ReadyAt: now.Add(farm.GrowTime)}
	} else {
		if !occupied {
			return FarmReceipt{}, nil, postgres.ErrConflict
		}
		if crop.Planter != input.Character {
			return FarmReceipt{}, nil, identity.ErrForbidden
		}
		if now.Before(crop.ReadyAt) {
			return FarmReceipt{}, nil, postgres.ErrConflict
		}
		release, err := s.Configs.ReadTx(ctx, tx, account, farmHarvestConfig)
		if err != nil {
			return FarmReceipt{}, nil, err
		}
		var rules FarmHarvestRules
		if err := json.Unmarshal(release.Value, &rules); err != nil {
			return FarmReceipt{}, nil, err
		}
		delete(state.Plots, plot)
		reward := assets.ItemStack{Key: "farm-turnip", Quantity: int64(rules.TurnipQuantity)}
		receipt.Reward = &reward
		writer, err := assets.LockCharacterTx(ctx, tx, input.Character)
		if err != nil {
			return FarmReceipt{}, nil, err
		}
		if err := writer.CreditReward(ctx, assets.GoldCurrency, "farm", receipt.ID, nil, reward); err != nil {
			return FarmReceipt{}, nil, err
		}
	}
	data, err := json.Marshal(state)
	if err != nil {
		return FarmReceipt{}, nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO farm_actions (id, world_id, character_id, request_id, operation, plot, revision)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, receipt.ID, world.ID, input.Character, request, input.Operation, plot, receipt.Revision); err != nil {
		return FarmReceipt{}, nil, err
	}
	return receipt, data, nil
}
