package game

import (
	"context"
	"crypto/sha256"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

func (s *Service) PersistDungeonClear(ctx context.Context, message outbox.Message) error {
	clear, err := dungeons.DecodeClear(message)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(message.Payload)
	_, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		if err := dungeons.RecordClearTx(ctx, tx, clear, digest[:]); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, s.objectives.RecordTx(ctx, tx, objectives.Event{Kind: objectives.DungeonCleared, Map: clear.Mode,
			Key: clear.Key(), At: clear.At, Characters: clear.Recipients})
	})
	return err
}
