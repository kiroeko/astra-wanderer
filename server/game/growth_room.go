package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

var (
	errGrowthCombat = &httpapi.HTTPError{Status: http.StatusConflict, Code: "character_growth_in_combat",
		Message: "wait until the expedition formation is out of combat"}
	errGrowthRoom = &httpapi.HTTPError{Status: http.StatusConflict, Code: "character_growth_room_required",
		Message: "apply character growth on the current expedition room"}
	errGrowthPublication = &httpapi.HTTPError{Status: http.StatusServiceUnavailable, Code: "character_growth_publication_pending",
		Message: "the growth was saved and is being applied to the room; retry with the same request key"}
)

type growthAuthority struct {
	caller           *identity.Identity
	seat             ExplorationSeat
	inventoryReceipt string
}

func (s *Service) roomGrowth(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
	var input struct {
		Seat   string        `json:"seat_character_id"`
		Change growthRequest `json:"change"`
	}
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Seat, 64) {
		return postgres.ErrInvalid
	}
	if s.Exploration == nil || s.SignalRoom == nil {
		return postgres.ErrNotFound
	}
	var result json.RawMessage
	err := s.Exploration.WithMember(r.PathValue("room"), caller, input.Seat, func(seat ExplorationSeat) error {
		var err error
		result, err = s.executeGrowth(r.Context(), caller.ID, r.Header.Get("Idempotency-Key"), input.Change,
			growthAuthority{caller: &caller, seat: seat})
		return err
	})
	return httpjson.OK(w, result, backpack.HTTPError(err))
}

func (r growthRequest) affectsCombat() bool {
	switch r.Operation {
	case "equipment", "equipment-upgrade", "equipment-destroy", "equipment-refine", "equipment-breakthrough",
		"experience", "breakthrough", "constellation", "skill":
		return true
	default:
		return false
	}
}

var errGrowthDungeon = &httpapi.HTTPError{Status: http.StatusConflict, Code: "character_growth_dungeon_locked",
	Message: "this operation is unavailable during the current dungeon phase"}

func (s *Service) checkDungeonGrowth(ctx context.Context, tx *sql.Tx, account string, request growthRequest, seat ExplorationSeat) error {
	if seat != nil && s.IsDungeonMode(seat.Observation().Mode) {
		return errGrowthDungeon
	}
	if s.HasDungeonSeat != nil {
		held, err := s.HasDungeonSeat(ctx, tx, account, "")
		if err != nil {
			return err
		}
		if held {
			return errGrowthDungeon
		}
	}
	preparing, ready, err := dungeons.PreparationTx(ctx, tx, account)
	if err != nil {
		return err
	}
	matchPreparing, matchReady, err := matchmaking.PreparationTx(ctx, tx, account, s.dungeonMatchModes(), "")
	if err != nil || (!preparing && !matchPreparing) {
		return err
	}
	switch request.Operation {
	case "equipment", "equipment-destroy":
		if !ready && !matchReady {
			return nil
		}
	}
	return errGrowthDungeon
}

type growthRoomHold struct {
	room     string
	token    string
	seat     netcode.ActorID
	snapshot combat.GrowthSnapshot
}

func (s *Service) beginGrowthHold(ctx context.Context, tx *sql.Tx, observation RoomObservation, account, key string) (growthRoomHold, error) {
	layout := s.layouts[observation.Mode]
	if !observation.HasActor || observation.Actor.ControlledBy == 0 || layout == nil || layout.Dungeon != nil {
		return growthRoomHold{}, errGrowthCombat
	}
	if err := formations.LockSaveTx(ctx, tx, account); err != nil {
		return growthRoomHold{}, err
	}
	if err := s.syncFormationProjection(ctx, tx, observation.ID, account); err != nil {
		return growthRoomHold{}, err
	}
	hold := growthRoomHold{room: observation.ID, token: growthReceipt(account+"/"+key, 0), seat: observation.Actor.ControlledBy}
	payload, _ := json.Marshal(combat.GrowthCommand{Phase: "prepare", Seat: hold.seat, Token: hold.token})
	result, err := s.SignalRoom(ctx, hold.room, combat.GrowthSignal, payload)
	if errors.Is(err, netcode.ErrSignalRejected) || errors.Is(err, netcode.ErrSignalUnsupported) {
		return growthRoomHold{}, errGrowthCombat
	}
	if err != nil {
		return hold, err
	}
	if err := json.Unmarshal(result, &hold.snapshot); err != nil {
		return hold, err
	}
	if !keys.Valid(hold.snapshot.ID, 64) || len(hold.snapshot.Slots) == 0 || len(hold.snapshot.Slots) > combat.FormationSize ||
		!slices.Contains(hold.snapshot.Slots, hold.snapshot.Active) {
		return hold, postgres.ErrConflict
	}
	for _, id := range slices.Sorted(maps.Keys(hold.snapshot.Health)) {
		health := hold.snapshot.Health[id]
		if !keys.Valid(id, 64) || health < 0 || health > 1_000_000 {
			return hold, postgres.ErrConflict
		}
		if err := combat.WriteHealthTx(ctx, tx, account, id, health); err != nil {
			return hold, err
		}
	}
	return hold, nil
}

func (s *Service) releaseGrowthHold(ctx context.Context, hold growthRoomHold) {
	if hold.room == "" {
		return
	}
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	payload, _ := json.Marshal(combat.GrowthCommand{Phase: "release", Seat: hold.seat, Token: hold.token})
	_, _ = s.SignalRoom(work, hold.room, combat.GrowthSignal, payload)
}

func (s *Service) stageGrowthProjection(ctx context.Context, tx *sql.Tx, account string, hold growthRoomHold, request growthRequest) (formations.RoomProjection, error) {
	formation, err := s.formationAdmission(ctx, tx, account, formations.Preset{ID: hold.snapshot.ID, Characters: hold.snapshot.Slots}, hold.snapshot.Active)
	if err != nil {
		return formations.RoomProjection{}, err
	}
	formation.Revision, err = formations.ReserveRevisionTx(ctx, tx)
	if err != nil {
		return formations.RoomProjection{}, err
	}
	command := combat.GrowthCommand{Phase: "apply", Seat: hold.seat, Token: hold.token, Formation: formation}
	if request.Operation == "experience" {
		command.Heal = request.Character
	}
	for _, id := range slices.Sorted(maps.Keys(hold.snapshot.Health)) {
		if slices.Contains(hold.snapshot.Slots, id) {
			continue
		}
		health, err := combat.ReadHealth(ctx, tx, account, id)
		if err != nil {
			return formations.RoomProjection{}, err
		}
		if health != nil && *health != hold.snapshot.Health[id] {
			member, err := s.ownedFormationProfile(ctx, tx, account, id)
			if err != nil {
				return formations.RoomProjection{}, err
			}
			member.Profile.Health = health
			command.Benched = append(command.Benched, member)
		}
	}
	return storeFormationProjection(ctx, tx, hold.room, account, formation.Revision, combat.GrowthSignal, command)
}
