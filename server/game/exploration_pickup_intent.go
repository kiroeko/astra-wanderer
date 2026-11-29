package game

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// One pending intent per character, plus a small number of completed retry
// receipts. The receipt has a wall-clock deadline and a separate tick window
// for matching the authority's eventual kill.
const (
	pickupIntentSeconds = 8
	pickupDefeatWindow  = 2
	pickupRecentLimit   = 8
	maxIntentTick       = (1 << 52) - 1
)

var errPickupIntentExpired = &backend.HTTPError{
	Status: http.StatusConflict, Code: "pickup_intent_expired", Message: "pickup intent expired",
}

type pickupIntentInput struct {
	Character string          `json:"character_id"`
	Epoch     uint64          `json:"room_epoch"`
	Guard     netcode.ActorID `json:"guard_actor"`
	After     netcode.Tick    `json:"after_tick"`
	Observed  netcode.Tick    `json:"observed_defeat_tick"`
}

func (input pickupIntentInput) valid() bool {
	return backend.ValidKey(input.Character, 64) && input.Epoch != 0 && input.Guard >= combat.FirstGuardActor &&
		input.After > 0 && input.After <= maxIntentTick && (input.Observed == 0 || input.Observed >= input.After && input.Observed <= maxIntentTick)
}

type pickupIntent struct {
	Room, Session, Epoch string
	Guard                netcode.ActorID
	After, Observed      netcode.Tick
	First, Last          netcode.Tick
	Position             exploration.Point
	Pickup               string
	Expired              bool
}

type pickupIntentResolution struct {
	Receipt *PickupReceipt `json:"receipt"`
}

func readPickupIntent(ctx context.Context, tx *sql.Tx, character, request string) (pickupIntent, error) {
	var intent pickupIntent
	err := tx.QueryRowContext(ctx, `SELECT room_id, session_id, room_epoch::text, guard_actor, after_tick, observed_tick,
		first_tick, last_tick, position_x, position_z, pickup_id, expires_at <= statement_timestamp()
		FROM exploration_pickup_intents WHERE character_id = $1 AND request_id = $2 FOR UPDATE`, character, request).
		Scan(&intent.Room, &intent.Session, &intent.Epoch, &intent.Guard, &intent.After, &intent.Observed,
			&intent.First, &intent.Last, &intent.Position.X, &intent.Position.Z, &intent.Pickup, &intent.Expired)
	return intent, err
}

func (s *Service) preparePickupIntent(ctx context.Context, room string, caller backend.Identity, request string, input pickupIntentInput) error {
	return s.Rooms.WithMember(room, caller.ID, input.Character, func(member backend.MemberRoom) error {
		place, grid, err := s.lootInteraction(member)
		if err != nil || input.Epoch != member.AuthorityEpoch() {
			if err != nil {
				return err
			}
			return backend.ErrConflict
		}
		layout := s.Layouts[place.mapKey]
		if layout.Drop == nil || uint64(input.Guard-combat.FirstGuardActor) >= uint64(len(layout.Guards)) {
			return backend.ErrNotFound
		}
		// Read the player and guard together before PostgreSQL waits on locks.
		tick, actor, guard, sampled := member.CompletedActors(input.Guard)
		reachable, err := s.interactionReachability(ctx, layout, member)
		if err != nil {
			return err
		}
		window := netcode.Tick(s.Rooms.ModeTickRate(place.mapKey) * pickupDefeatWindow)
		_, err = backend.InTx(ctx, s.Store, func(tx *sql.Tx) (struct{}, error) {
			if err := s.fenceIntent(ctx, tx, place, caller, input.Character); err != nil {
				return struct{}{}, err
			}
			if _, err := lockLootCharacter(ctx, tx, caller.ID, input.Character); err != nil {
				return struct{}{}, err
			}
			epoch := strconv.FormatUint(input.Epoch, 10)
			prior, err := readPickupIntent(ctx, tx, input.Character, request)
			if err == nil {
				if prior.Room != room || prior.Session != caller.SessionID || prior.Epoch != epoch || prior.Guard != input.Guard ||
					prior.After != input.After || prior.Observed != input.Observed {
					return struct{}{}, backend.ErrConflict
				}
				if prior.Expired {
					return struct{}{}, errPickupIntentExpired
				}
				return struct{}{}, nil
			}
			if !backend.IsMissing(err) {
				return struct{}{}, err
			}
			first, last, err := pickupDefeatTicks(input, tick, window, combat.ReadView(guard).GetHealth() > 0)
			target := exploration.Point{X: guard.X, Z: guard.Z}
			if err != nil || !sampled || combat.ReadView(actor).GetHealth() <= 0 || guard.Space != actor.Space ||
				!inPickupRange(actor, target, grid) || !reachable(actor, target) {
				return struct{}{}, errInteractionOutOfRange
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM exploration_pickup_intents WHERE character_id = $1
				AND expires_at <= statement_timestamp()`, input.Character); err != nil {
				return struct{}{}, err
			}
			var recent, pending int
			if err := tx.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE pickup_id = '')
				FROM exploration_pickup_intents WHERE character_id = $1`, input.Character).Scan(&recent, &pending); err != nil {
				return struct{}{}, err
			}
			if recent >= pickupRecentLimit || pending != 0 {
				return struct{}{}, backend.ErrConflict
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO exploration_pickup_intents (character_id, request_id, session_id, room_id,
				room_epoch, guard_actor, after_tick, observed_tick, first_tick, last_tick, position_x, position_z, expires_at)
				VALUES ($1,$2,$3,$4,$5::numeric,$6,$7,$8,$9,$10,$11,$12,statement_timestamp()+make_interval(secs => $13::integer))`,
				input.Character, request, caller.SessionID, room, epoch, input.Guard, input.After, input.Observed, first, last, actor.X, actor.Z,
				pickupIntentSeconds)
			return struct{}{}, err
		})
		return err
	})
}

func pickupDefeatTicks(input pickupIntentInput, tick, window netcode.Tick, guardAlive bool) (netcode.Tick, netcode.Tick, error) {
	if tick == 0 || window == 0 || input.After > tick || tick-input.After > window || input.Observed > tick {
		return 0, 0, errInteractionOutOfRange
	}
	if input.Observed != 0 {
		return input.Observed, input.Observed, nil
	}
	if guardAlive {
		return tick + 1, tick + window, nil
	}
	return input.After, tick, nil
}

func (s *Service) fenceIntent(ctx context.Context, tx *sql.Tx, place lootLocation, caller backend.Identity, character string) error {
	if place.worldID != "" {
		return s.Rooms.FencePersonalAction(ctx, tx, place.member, caller, character)
	}
	return nil
}

func (s *Service) resolvePickupIntent(ctx context.Context, room string, caller backend.Identity, character, request string) (pickupIntentResolution, error) {
	var resolution pickupIntentResolution
	err := s.Rooms.WithMember(room, caller.ID, character, func(member backend.MemberRoom) error {
		place, grid, err := s.lootInteraction(member)
		if err != nil {
			return err
		}
		layout := s.Layouts[place.mapKey]
		catalog, err := layout.CollisionCatalog()
		if err != nil {
			return err
		}
		resolution, err = backend.InTx(ctx, s.Store, func(tx *sql.Tx) (pickupIntentResolution, error) {
			if err := s.fenceIntent(ctx, tx, place, caller, character); err != nil {
				return pickupIntentResolution{}, err
			}
			profile, err := lockLootCharacter(ctx, tx, caller.ID, character)
			if err != nil {
				return pickupIntentResolution{}, err
			}
			var opened map[string]bool
			if place.worldID != "" && catalog.HasPuzzleDoors() {
				opened, err = readOpenMechanisms(ctx, tx, place.worldID, place.mapKey)
				if err != nil {
					return pickupIntentResolution{}, err
				}
			}
			return redeemPickupIntent(ctx, tx, place, profile, request, caller.SessionID, member.AuthorityEpoch(), grid,
				func(from, to exploration.Point) bool { return catalog.InteractionSegmentClear(from, to, opened) })
		})
		return err
	})
	return resolution, err
}

func redeemPickupIntent(ctx context.Context, tx *sql.Tx, place lootLocation, profile backend.Character,
	request, session string, epoch uint64, grid netcode.RecordGrid, reachable func(exploration.Point, exploration.Point) bool) (pickupIntentResolution, error) {
	intent, err := readPickupIntent(ctx, tx, profile.ID, request)
	if backend.IsMissing(err) || err == nil && (intent.Room != place.room || intent.Session != session ||
		intent.Epoch != strconv.FormatUint(epoch, 10)) {
		return pickupIntentResolution{}, backend.ErrNotFound
	}
	if err != nil {
		return pickupIntentResolution{}, err
	}
	if intent.Expired {
		return pickupIntentResolution{}, errPickupIntentExpired
	}
	dropID := intent.Pickup
	if dropID == "" {
		order := "DESC"
		if intent.Observed == 0 && intent.First > intent.After {
			// The guard was still alive. Match its first eligible defeat.
			order = "ASC"
		}
		err = tx.QueryRowContext(ctx, `SELECT id FROM exploration_drops WHERE character_id = $1 AND room_id = $2
			AND world_id IS NOT DISTINCT FROM NULLIF($3,'') AND map_key = $4 AND defeat_epoch = $5::numeric
			AND guard_actor <> 0 AND guard_actor = $6 AND defeat_tick BETWEEN $7::numeric AND $8::numeric ORDER BY defeat_tick `+order+` LIMIT 1`,
			profile.ID, place.room, place.worldID, place.mapKey, intent.Epoch, intent.Guard,
			strconv.FormatUint(uint64(intent.First), 10), strconv.FormatUint(uint64(intent.Last), 10)).Scan(&dropID)
		if backend.IsMissing(err) {
			return pickupIntentResolution{}, nil
		}
		if err != nil {
			return pickupIntentResolution{}, err
		}
	}
	receipt, err := claimLoot(ctx, tx, place, profile, dropID, func(drop Loot) bool {
		// Verify the canonical drop's final position against the authoritative
		// pose saved at the input. The current player may already be far away.
		return inPickupRange(netcode.ActorState{X: intent.Position.X, Z: intent.Position.Z}, drop.Position, grid) &&
			reachable(intent.Position, drop.Position)
	})
	if err != nil {
		return pickupIntentResolution{}, err
	}
	if intent.Pickup == "" {
		if _, err = tx.ExecContext(ctx, `UPDATE exploration_pickup_intents SET pickup_id = $3 WHERE character_id = $1 AND request_id = $2`,
			profile.ID, request, dropID); err != nil {
			return pickupIntentResolution{}, err
		}
	}
	return pickupIntentResolution{Receipt: &receipt}, nil
}
