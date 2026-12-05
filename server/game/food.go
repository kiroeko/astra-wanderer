package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

var (
	errFoodContext = &httpapi.HTTPError{Status: http.StatusConflict, Code: "food_unavailable_here",
		Message: "this food can be used in a permanent exploration world"}
	errFoodTarget = &httpapi.HTTPError{Status: http.StatusConflict, Code: "food_target_unavailable",
		Message: "a living fighter must select an eligible downed character in the active formation"}
	errFoodMissing = &httpapi.HTTPError{Status: http.StatusConflict, Code: "food_item_missing",
		Message: "the backpack lacks this food"}
	errFoodProjection = &httpapi.HTTPError{Status: http.StatusServiceUnavailable, Code: "food_effect_pending",
		Message: "the effect was saved and is being applied to the room; retry with the same request key"}
)

type foodRequest struct {
	Seat      string `json:"seat_character_id"`
	Character string `json:"character_id"`
	Item      string `json:"item"`
}

type foodReceipt struct {
	Item   string           `json:"item"`
	Effect string           `json:"effect"`
	Health int32            `json:"health"`
	Buff   combat.TimedBuff `json:"buff"`
}

func (s *Service) registerFood(routes GameplayRoutes) {
	routes.Protect("GET /v1/player-save/character-buffs", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		buffs, err := combat.ReadTimedBuffs(r.Context(), s.Store.DB(), caller.ID)
		return httpjson.OK(w, buffs, err)
	})
	routes.ProtectRoom("POST /v1/rooms/{room}/food/use", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		var input foodRequest
		request := r.Header.Get("Idempotency-Key")
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(request, 96) ||
			!keys.Valid(input.Seat, 64) || !keys.Valid(input.Character, 64) || !keys.Valid(input.Item, 64) {
			return postgres.ErrInvalid
		}
		receipt, err := s.useFood(r.Context(), r.PathValue("room"), caller, input, request)
		return httpjson.OK(w, receipt, backpack.HTTPError(err))
	})
}

func (s *Service) useFood(ctx context.Context, room string, caller identity.Identity, input foodRequest, key string) (json.RawMessage, error) {
	if s.Exploration == nil || s.SignalRoom == nil {
		return nil, postgres.ErrNotFound
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	var response json.RawMessage
	err := s.Exploration.WithMemberTransition(ctx, room, caller, input.Seat, func(seat ExplorationSeat) error {
		var projection formationProjection
		result, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (json.RawMessage, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return nil, err
			}
			if err := formations.LockSaveTx(ctx, tx, caller.ID); err != nil {
				return nil, err
			}
			var same bool
			var saved json.RawMessage
			err := tx.QueryRowContext(ctx, `SELECT item_key=$3 AND character_id=$4,response FROM player_food_actions
				WHERE account_id=$1 AND request_id=$2`, caller.ID, key, input.Item, input.Character).Scan(&same, &saved)
			if !postgres.IsMissing(err) {
				if err == nil && !same {
					return nil, postgres.ErrConflict
				}
				if err == nil {
					projection, err = s.readPendingFormationProjection(ctx, tx, room, caller.ID)
				}
				return saved, err
			}
			var receipt foodReceipt
			receipt, projection, err = s.commitFoodEffect(ctx, tx, seat.Observation(), caller.ID, input, key)
			if err != nil {
				return nil, err
			}
			saved, err = json.Marshal(receipt)
			if err != nil {
				return nil, err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO player_food_actions (account_id,request_id,item_key,character_id,response)
				VALUES ($1,$2,$3,$4,$5::jsonb)`, caller.ID, key, input.Item, input.Character, saved)
			return saved, err
		})
		if err != nil {
			return err
		}
		apply, stop := context.WithTimeout(context.WithoutCancel(ctx), 1500*time.Millisecond)
		defer stop()
		if err := s.applyFormationProjection(apply, s.Store.DB(), projection); err != nil {
			return errFoodProjection
		}
		response = result
		return nil
	})
	return response, err
}

func (s *Service) commitFoodEffect(ctx context.Context, tx *sql.Tx, member RoomObservation, account string, input foodRequest, key string) (foodReceipt, formationProjection, error) {
	rule, effect, exists := s.food.lookup(input.Item)
	if !exists {
		return foodReceipt{}, formationProjection{}, postgres.ErrInvalid
	}
	layout := s.layouts[member.Mode]
	if layout == nil || layout.Home || layout.Dungeon != nil || !member.Personal || member.WorldID == "" {
		return foodReceipt{}, formationProjection{}, errFoodContext
	}
	root := layout.Key
	if layout.Parent != "" {
		root = layout.Parent
	}
	if s.worldPolicies[root].Lifetime != WorldPermanent || !member.HasActor || member.Actor.ControlledBy == 0 {
		return foodReceipt{}, formationProjection{}, errFoodContext
	}
	if err := s.syncFormationProjection(ctx, tx, member.ID, account); err != nil {
		return foodReceipt{}, formationProjection{}, err
	}
	command := combat.RevivalEffectCommand{Seat: member.Actor.ControlledBy, Character: input.Character, InCombat: rule.InCombat}
	observed, err := json.Marshal(command)
	if err != nil {
		return foodReceipt{}, formationProjection{}, err
	}
	observed, err = s.SignalRoom(ctx, member.ID, combat.CharacterRevivalEffectSignal, observed)
	if errors.Is(err, netcode.ErrSignalRejected) {
		return foodReceipt{}, formationProjection{}, errFoodTarget
	}
	if err != nil {
		return foodReceipt{}, formationProjection{}, err
	}
	var target combat.RevivalEffectTarget
	if json.Unmarshal(observed, &target) != nil || !target.ValidFor(input.Character) {
		return foodReceipt{}, formationProjection{}, errFoodTarget
	}
	current, err := formations.Revision(ctx, tx, account)
	if err != nil {
		return foodReceipt{}, formationProjection{}, err
	}
	if target.Revision != current {
		return foodReceipt{}, formationProjection{}, postgres.ErrConflict
	}
	if _, err := characters.ReadOwned(ctx, tx, account, input.Character); err != nil {
		return foodReceipt{}, formationProjection{}, err
	}
	writer, err := backpack.LockTx(ctx, tx, account)
	if err != nil {
		return foodReceipt{}, formationProjection{}, err
	}
	spent, err := writer.Spend(ctx, assets.GoldCurrency, "food-use", key, nil, assets.ItemStack{Key: input.Item, Quantity: 1})
	if err != nil {
		return foodReceipt{}, formationProjection{}, err
	}
	if !spent {
		return foodReceipt{}, formationProjection{}, errFoodMissing
	}
	buff, err := combat.ApplyTimedBuffTx(ctx, tx, input.Character, effect.Restriction)
	if err != nil {
		return foodReceipt{}, formationProjection{}, err
	}
	command.Health = min(effect.Health, target.MaxHealth)
	command.Formation = target.ID
	for _, character := range target.Slots {
		health := target.Health[character]
		if character == input.Character {
			health = command.Health
		}
		if err := combat.WriteHealthTx(ctx, tx, account, character, health); err != nil {
			return foodReceipt{}, formationProjection{}, err
		}
	}
	command.Revision, err = formations.ReserveRevisionTx(ctx, tx)
	if err != nil {
		return foodReceipt{}, formationProjection{}, err
	}
	projection, err := storeFormationProjection(ctx, tx, member.ID, account, command.Revision, combat.CharacterRevivalEffectSignal, command)
	return foodReceipt{Item: input.Item, Effect: effect.Key, Health: command.Health, Buff: buff}, projection, err
}
