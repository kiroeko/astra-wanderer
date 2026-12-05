package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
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
		Message: "this food cannot be used in the current scene"}
	errFoodTarget = &httpapi.HTTPError{Status: http.StatusConflict, Code: "food_target_unavailable",
		Message: "this effect has no eligible target in the active formation"}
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
	Item   string            `json:"item"`
	Effect string            `json:"effect"`
	Health int32             `json:"health"`
	Buff   *combat.TimedBuff `json:"buff,omitempty"`
	before int32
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
		var projection formations.RoomProjection
		member := seat.Observation()
		command := combat.CharacterEffectCommand{Phase: combat.FormationPrepare, Token: rand.Text(), Seat: member.Actor.ControlledBy,
			Character: input.Character}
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
					projection, err = formations.PendingProjection(ctx, tx, room, caller.ID, s.questHost)
				}
				return saved, err
			}
			var receipt foodReceipt
			receipt, projection, err = s.commitFoodEffect(ctx, tx, member, caller.ID, input, key, &command)
			if err != nil {
				return nil, err
			}
			saved, err = json.Marshal(receipt)
			if err != nil {
				return nil, err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO player_food_actions (account_id,request_id,item_key,character_id,response)
				VALUES ($1,$2,$3,$4,$5::jsonb)`, caller.ID, key, input.Item, input.Character, saved)
			if err == nil && command.Target != combat.EffectDowned && command.Health > 0 {
				// A live target can take damage while the transaction is writing.
				// Recheck its sample before committing a heal and its receipt.
				check := combat.CharacterEffectCommand{Phase: combat.FormationPrepare, Token: command.Token,
					Seat: command.Seat, Character: command.Character, Target: command.Target, InCombat: command.InCombat}
				target, checkErr := s.readFoodEffectTarget(ctx, member.ID, check)
				if checkErr != nil {
					return nil, checkErr
				}
				if target.Health[command.Character] != receipt.before {
					return nil, errFoodTarget
				}
			}
			return saved, err
		})
		if err != nil {
			release, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer stop()
			command.Phase = combat.FormationRelease
			payload, _ := json.Marshal(command)
			_, _ = s.SignalRoom(release, room, combat.CharacterEffectSignal, payload)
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

func (s *Service) commitFoodEffect(ctx context.Context, tx *sql.Tx, member RoomObservation, account string, input foodRequest, key string,
	command *combat.CharacterEffectCommand,
) (foodReceipt, formations.RoomProjection, error) {
	rule, effect, exists := s.food.lookup(input.Item)
	if !exists {
		return foodReceipt{}, formations.RoomProjection{}, postgres.ErrInvalid
	}
	scene := s.foodScene(member)
	if !slices.Contains(rule.Scenes, scene) || scene == "home" && effect.Health != 0 ||
		!member.HasActor || member.Actor.ControlledBy == 0 {
		return foodReceipt{}, formations.RoomProjection{}, errFoodContext
	}
	if err := s.syncFormationProjection(ctx, tx, member.ID, account); err != nil {
		return foodReceipt{}, formations.RoomProjection{}, err
	}
	command.InCombat = rule.InCombat
	command.Target = rule.Target
	target, err := s.readFoodEffectTarget(ctx, member.ID, *command)
	if err != nil {
		return foodReceipt{}, formations.RoomProjection{}, err
	}
	current, err := formations.Revision(ctx, tx, account)
	if err != nil {
		return foodReceipt{}, formations.RoomProjection{}, err
	}
	if target.Revision != current {
		return foodReceipt{}, formations.RoomProjection{}, postgres.ErrConflict
	}
	if _, err := characters.ReadOwned(ctx, tx, account, input.Character); err != nil {
		return foodReceipt{}, formations.RoomProjection{}, err
	}
	writer, err := backpack.LockTx(ctx, tx, account)
	if err != nil {
		return foodReceipt{}, formations.RoomProjection{}, err
	}
	spent, err := writer.Spend(ctx, assets.GoldCurrency, "food-use", key, nil, assets.ItemStack{Key: input.Item, Quantity: 1})
	if err != nil {
		return foodReceipt{}, formations.RoomProjection{}, err
	}
	if !spent {
		return foodReceipt{}, formations.RoomProjection{}, errFoodMissing
	}
	var buff *combat.TimedBuff
	if effect.Restriction.Key != "" {
		layer, err := combat.ApplyTimedBuffTx(ctx, tx, input.Character, effect.Restriction)
		if err != nil {
			return foodReceipt{}, formations.RoomProjection{}, err
		}
		buff = &layer
	}
	buffs, err := combat.ReadCharacterBuffs(ctx, tx, input.Character)
	if err != nil {
		return foodReceipt{}, formations.RoomProjection{}, err
	}
	command.Buffs = combat.StoredBuffLayers(buffs)
	command.Health = min(effect.Health, target.MaxHealth)
	command.Phase = combat.FormationApply
	command.Formation = target.ID
	health := effect.HealthAfter(target.Health[input.Character], target.MaxHealth)
	if command.Health != 0 {
		if err := combat.WriteHealthTx(ctx, tx, account, input.Character, health); err != nil {
			return foodReceipt{}, formations.RoomProjection{}, err
		}
	}
	command.Revision, err = formations.ReserveRevisionTx(ctx, tx)
	if err != nil {
		return foodReceipt{}, formations.RoomProjection{}, err
	}
	projection, err := storeFormationProjection(ctx, tx, member.ID, account, command.Revision, combat.CharacterEffectSignal, command)
	return foodReceipt{Item: input.Item, Effect: effect.Key, Health: health, Buff: buff, before: target.Health[input.Character]}, projection, err
}

func (s *Service) readFoodEffectTarget(ctx context.Context, room string, command combat.CharacterEffectCommand) (combat.CharacterEffectTarget, error) {
	payload, err := json.Marshal(command)
	if err != nil {
		return combat.CharacterEffectTarget{}, err
	}
	payload, err = s.SignalRoom(ctx, room, combat.CharacterEffectSignal, payload)
	if errors.Is(err, netcode.ErrSignalRejected) {
		return combat.CharacterEffectTarget{}, errFoodTarget
	}
	if err != nil {
		return combat.CharacterEffectTarget{}, err
	}
	var target combat.CharacterEffectTarget
	if json.Unmarshal(payload, &target) != nil || !target.ValidFor(command.Character, command.Target) {
		return combat.CharacterEffectTarget{}, errFoodTarget
	}
	return target, nil
}

func (s *Service) foodScene(member RoomObservation) string {
	layout := s.layouts[member.Mode]
	if layout == nil {
		return ""
	}
	if layout.Dungeon != nil {
		return "dungeon"
	}
	if !member.Personal || member.WorldID == "" {
		return ""
	}
	if layout.Home {
		return "home"
	}
	root := s.landings().MainWorldRoot(member.Mode)
	if root != "" && s.worldPolicies[root].Lifetime == WorldPermanent {
		return "world"
	}
	return ""
}
