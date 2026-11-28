package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/gameplay/farm"
	"github.com/kiroeko/astra-wanderer/server/netcode"
)

func FarmMode() Mode {
	return Mode{Key: farm.Mode, Name: "共耕农场", Labels: []string{"language", "purpose"}, Persistent: true, Options: netcode.RoomOptions{
		Config: netcode.DefaultRoomConfig(), Initial: []byte(`{"plots":{}}`), NewWorld: farm.NewWorld, Ruleset: farm.ReplayRuleset,
	}}
}

type farmOperation struct {
	Character string `json:"character_id"`
	Operation string `json:"operation"`
}

type FarmReceipt struct {
	ID        string     `json:"id"`
	Operation string     `json:"operation"`
	Plot      string     `json:"plot"`
	Revision  uint64     `json:"revision"`
	Reward    *ItemStack `json:"reward,omitempty"`
}

var harvestedCrop = ItemStack{Key: "farm-turnip", Quantity: 1}

func (a *API) registerFarmRoutes() {
	a.protect("POST /v1/rooms/{room}/farm/{plot}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		room, plot := r.PathValue("room"), r.PathValue("plot")
		if forwarded, err := a.routeRoom(w, r, room); forwarded || err != nil {
			return err
		}
		var input farmOperation
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		receipt, err := a.rooms.farmAction(r.Context(), room, user.ID, plot, r.Header.Get("Idempotency-Key"), input)
		return respond(w, receipt, err)
	})
}

func (r *Rooms) farmAction(ctx context.Context, room, account, plot, request string, input farmOperation) (FarmReceipt, error) {
	if !validKey(request, 96) || !validKey(input.Character, 64) || !farm.ValidPlot(plot) ||
		input.Operation != "plant" && input.Operation != "harvest" {
		return FarmReceipt{}, ErrInvalid
	}
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	placed, err := r.connectedPlacement(room, account, input.Character)
	if err != nil {
		return FarmReceipt{}, err
	}
	view, err := r.Get(room)
	if err != nil {
		return FarmReceipt{}, err
	}
	if view.Mode != farm.Mode || view.WorldID == "" {
		return FarmReceipt{}, ErrNotFound
	}
	result, err := r.store.tendFarm(ctx, r.directory, view, plot, request, input)
	if err != nil {
		return FarmReceipt{}, err
	}
	if err := placed.room.OfferWorldState(result.world.Revision, result.world.Data); err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
		return FarmReceipt{}, err
	}
	return result.receipt, nil
}

type farmResult struct {
	world   persistedWorld
	receipt FarmReceipt
}

func (s *Store) tendFarm(ctx context.Context, host *roomDirectory, view RoomView, plot, request string, input farmOperation) (farmResult, error) {
	return withTx(ctx, s, func(tx *sql.Tx) (farmResult, error) {
		if host != nil {
			var id string
			err := tx.QueryRowContext(ctx, `SELECT h.id FROM hosted_rooms r
				JOIN room_hosts h ON r.host_id = h.id WHERE r.id = ? AND r.world_id = ?
				AND h.id = ? AND h.incarnation = ? AND h.lease_until > UTC_TIMESTAMP(6) FOR UPDATE`,
				view.ID, view.WorldID, host.node.ID, host.incarnation).Scan(&id)
			if isMissing(err) {
				return farmResult{}, errHostUnavailable
			}
			if err != nil {
				return farmResult{}, err
			}
		}
		world, err := scanWorld(tx.QueryRowContext(ctx, `SELECT `+worldColumns+` FROM world_states WHERE id = ? FOR UPDATE`, view.WorldID))
		if err != nil {
			return farmResult{}, err
		}
		receipt, err := previousFarmAction(ctx, tx, world.ID, input.Character, request)
		if err != nil || receipt.ID != "" {
			if err == nil && (receipt.Operation != input.Operation || receipt.Plot != plot) {
				return farmResult{}, ErrConflict
			}
			return farmResult{world: world, receipt: receipt}, err
		}
		return applyFarmAction(ctx, tx, world, plot, request, input)
	})
}

func previousFarmAction(ctx context.Context, tx *sql.Tx, world, character, request string) (FarmReceipt, error) {
	var receipt FarmReceipt
	var reward ItemStack
	err := tx.QueryRowContext(ctx, `SELECT f.id, f.operation, f.plot, f.revision, COALESCE(l.item_key, ''), COALESCE(l.item_delta, 0)
		FROM farm_actions f LEFT JOIN asset_ledger l ON l.character_id = f.character_id AND l.source = 'farm' AND l.receipt_id = f.id
		WHERE f.world_id = ? AND f.character_id = ? AND f.request_id = ?`, world, character, request).
		Scan(&receipt.ID, &receipt.Operation, &receipt.Plot, &receipt.Revision, &reward.Key, &reward.Quantity)
	if isMissing(err) {
		return FarmReceipt{}, nil
	}
	if err == nil && reward.Key != "" {
		receipt.Reward = &reward
	}
	return receipt, err
}

func applyFarmAction(ctx context.Context, tx *sql.Tx, world persistedWorld, plot, request string, input farmOperation) (farmResult, error) {
	state, err := farm.Load(world.Data)
	if err != nil {
		return farmResult{}, err
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT UTC_TIMESTAMP(6)`).Scan(&now); err != nil {
		return farmResult{}, err
	}
	crop, occupied := state.Plots[plot]
	receipt := FarmReceipt{ID: rand.Text(), Operation: input.Operation, Plot: plot, Revision: world.Revision + 1}
	if input.Operation == "plant" {
		if occupied {
			return farmResult{}, ErrConflict
		}
		state.Plots[plot] = farm.Crop{Planter: input.Character, ReadyAt: now.Add(farm.GrowTime)}
	} else {
		if !occupied {
			return farmResult{}, ErrConflict
		}
		if crop.Planter != input.Character {
			return farmResult{}, ErrForbidden
		}
		if now.Before(crop.ReadyAt) {
			return farmResult{}, ErrConflict
		}
		delete(state.Plots, plot)
		reward := harvestedCrop
		receipt.Reward = &reward
		if err := addItem(ctx, tx, input.Character, reward); err != nil {
			return farmResult{}, err
		}
		if err := recordAssets(ctx, tx, input.Character, "farm", receipt.ID, 0, reward); err != nil {
			return farmResult{}, err
		}
	}
	data, err := json.Marshal(state)
	if err != nil {
		return farmResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE world_states SET state_data = ?, revision = ? WHERE id = ?`,
		data, receipt.Revision, world.ID); err != nil {
		return farmResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO farm_actions (id, world_id, character_id, request_id, operation, plot, revision)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, receipt.ID, world.ID, input.Character, request, input.Operation, plot, receipt.Revision); err != nil {
		return farmResult{}, err
	}
	world.Data, world.Revision = data, receipt.Revision
	return farmResult{world: world, receipt: receipt}, nil
}
