package dungeons

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

func HasEntryReservationTx(ctx context.Context, tx *sql.Tx, account string) (bool, error) {
	var held bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM dungeon_entry_reservations
		WHERE account_id=$1 AND expires_at>clock_timestamp())`, account).Scan(&held)
	return held, err
}

func BeginEntryReservationTx(ctx context.Context, tx *sql.Tx, room, token string, accounts []string) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO dungeon_entry_reservations (account_id,room_id,token)
		SELECT id,$2,$3 FROM unnest($1::varchar[]) AS members(id)
		ON CONFLICT (account_id) DO UPDATE SET room_id=EXCLUDED.room_id,token=EXCLUDED.token,expires_at=EXCLUDED.expires_at
		WHERE dungeon_entry_reservations.expires_at<=clock_timestamp()`, accounts, room, token)
	return changedEntryReservations(result, err, len(accounts))
}

func FinishEntryReservationTx(ctx context.Context, tx *sql.Tx, room, token string, accounts []string) error {
	result, err := tx.ExecContext(ctx, `DELETE FROM dungeon_entry_reservations
		WHERE account_id=ANY($1::varchar[]) AND room_id=$2 AND token=$3 AND expires_at>clock_timestamp()`, accounts, room, token)
	return changedEntryReservations(result, err, len(accounts))
}

func ReleaseEntryReservation(ctx context.Context, db *sql.DB, room, token string, accounts []string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM dungeon_entry_reservations
		WHERE account_id=ANY($1::varchar[]) AND room_id=$2 AND token=$3`, accounts, room, token)
	return err
}

func PruneEntryReservations(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `DELETE FROM dungeon_entry_reservations WHERE account_id IN (
		SELECT account_id FROM dungeon_entry_reservations WHERE expires_at<=statement_timestamp()
		ORDER BY expires_at,account_id LIMIT 128 FOR UPDATE SKIP LOCKED)`)
	return err
}

func changedEntryReservations(result sql.Result, err error, expected int) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != int64(expected) {
		return postgres.ErrConflict
	}
	return err
}
