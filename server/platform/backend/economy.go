package backend

import (
	"context"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/application/settlement"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

type Payout = settlement.Payout
type Inventory = economyapp.Inventory
type RoomReward = settlement.RoomReward
type RewardReceipt = economyapp.RewardReceipt

func (s *Store) ApplyRoomReward(ctx context.Context, result RoomReward) error {
	return settlement.ApplyRoomReward(ctx, s.db, GoldCurrency, inbox.NotifyTx, result)
}

func (s *Store) ownsCharacter(ctx context.Context, account, character string) error {
	return economyapp.RequireCharacterOwner(ctx, s.db, account, character)
}
