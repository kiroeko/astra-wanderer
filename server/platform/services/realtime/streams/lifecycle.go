package streams

import (
	"context"
	"crypto/rand"
	"database/sql"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/topics"
)

type OpenOptions struct {
	Accounts []string
	Lifetime time.Duration
}

type MemberStatus struct {
	Status string `json:"status"`
	Hidden bool   `json:"hidden"`
}

func ValidStatus(status MemberStatus) bool {
	return len(status.Status) <= 256 && utf8.ValidString(status.Status) && !strings.ContainsRune(status.Status, 0)
}

// OpenStream opens a bounded private stream for accounts authorized
// by the calling game feature. Both its key and audience are server-owned.
func Open(ctx context.Context, db *sql.DB, kind, key string, options OpenOptions) (Stream, error) {
	if !keys.Valid(kind, 32) || !keys.Valid(key, 64) || len(options.Accounts) == 0 || len(options.Accounts) > MemberLimit ||
		options.Lifetime < time.Second || options.Lifetime > 24*time.Hour || options.Lifetime%time.Second != 0 {
		return Stream{}, ErrInvalid
	}
	accounts := slices.Clone(options.Accounts)
	slices.Sort(accounts)
	accounts = slices.Compact(accounts)
	for _, account := range accounts {
		if !keys.Valid(account, 64) {
			return Stream{}, ErrInvalid
		}
	}
	return postgres.InTx(ctx, db, func(tx *sql.Tx) (Stream, error) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM realtime_streams WHERE kind = $1 AND stream_key = $2 AND expires_at <= statement_timestamp()`, kind, key); err != nil {
			return Stream{}, err
		}
		stream := Stream{ID: rand.Text(), Kind: kind, Key: key}
		err := tx.QueryRowContext(ctx, `INSERT INTO realtime_streams (id, kind, stream_key, expires_at)
			VALUES ($1, $2, $3, statement_timestamp() + $4 * INTERVAL '1 second') RETURNING expires_at`,
			stream.ID, kind, key, int(options.Lifetime/time.Second)).Scan(&stream.ExpiresAt)
		if err != nil {
			return Stream{}, postgres.DuplicateRecord(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO realtime_stream_accounts (stream_id, account_id)
			SELECT $1, account FROM unnest($2::text[]) account ORDER BY account COLLATE "C"`, stream.ID, accounts); err != nil {
			if postgres.SQLState(err) == "23503" {
				return Stream{}, ErrNotFound
			}
			return Stream{}, err
		}
		return stream, nil
	})
}

func Kick(ctx context.Context, db *sql.DB, stream, presence string) error {
	if !ValidID(stream) || !ValidID(presence) {
		return ErrInvalid
	}
	_, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		if _, err := lockStream(ctx, tx, stream); err != nil {
			return struct{}{}, err
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM realtime_stream_members WHERE stream_id = $1 AND presence_id = $2`, stream, presence)
		return struct{}{}, topics.AdvanceOnChange(ctx, tx, Topic(stream), result, err)
	})
	return err
}

func Close(ctx context.Context, db *sql.DB, stream string) error {
	if !ValidID(stream) {
		return ErrInvalid
	}
	_, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		result, err := tx.ExecContext(ctx, `DELETE FROM realtime_streams WHERE id = $1`, stream)
		return struct{}{}, topics.AdvanceOnChange(ctx, tx, Topic(stream), result, err)
	})
	return err
}
