package chat

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/topics"
)

// Effects attach notification and joined delivery to the history transaction.
type Effects struct {
	NotifyDirect   func(context.Context, *sql.Tx, string, string, string, any) error
	JoinedDelivery bool
}

type Repository struct {
	db      *sql.DB
	effects Effects
}

func New(db *sql.DB, effects Effects) (*Repository, error) {
	if db == nil {
		return nil, errors.New("chat requires a database")
	}
	return &Repository{db: db, effects: effects}, nil
}

type rowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const notBlockedSQL = `NOT EXISTS (SELECT 1 FROM account_blocks b WHERE (b.blocker_id = a.id AND b.target_id = $1)
	OR (b.blocker_id = $1 AND b.target_id = a.id))`

type Page struct {
	Messages []Message `json:"messages"`
	Older    string    `json:"older,omitempty"`
	Newer    string    `json:"newer"`
}

const DefaultPageSize = 50

func (s Repository) Send(ctx context.Context, account string, channel Channel, requestID, text string) (Message, error) {
	text, err := NormalizeText(text)
	if err != nil || !keys.Valid(requestID, 96) {
		return Message{}, ErrInvalid
	}
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (Message, error) {
		if err := LockWriterTx(ctx, tx, account, channel); err != nil {
			return Message{}, err
		}
		return s.PublishPersistentTx(ctx, tx, channel, account, requestID, text)
	})
}

func LockWriterTx(ctx context.Context, tx *sql.Tx, account string, channel Channel) error {
	ids := []string{account}
	if channel.Peer != "" {
		ids = []string{min(account, channel.Peer), max(account, channel.Peer)}
	}
	if err := identity.LockAccounts(ctx, tx, ids...); err != nil {
		if postgres.IsMissing(err) {
			return ErrNotFound
		}
		return err
	}
	return checkChatMutationAccess(ctx, tx, account, channel)
}

// A nil edit withdraws the message. Editing keeps the original send request
// for retries; withdrawal keeps the message ID for pagination and deduplication.
func (s Repository) ChangeOwn(ctx context.Context, account string, channel Channel, id uint64, edit *string) (Message, error) {
	var text string
	if edit != nil {
		var err error
		text, err = NormalizeText(*edit)
		if err != nil {
			return Message{}, err
		}
	}
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (Message, error) {
		if err := checkChatMutationAccess(ctx, tx, account, channel); err != nil {
			return Message{}, err
		}
		if id > math.MaxInt64 {
			return Message{}, ErrNotFound
		}
		var removed bool
		err := tx.QueryRowContext(ctx, `SELECT removed_at IS NOT NULL FROM chat_messages
			WHERE id = $1 AND sender_id = $2 AND scope = $3 AND channel_key = $4 FOR UPDATE`,
			id, account, channel.Scope, channel.Key).Scan(&removed)
		if postgres.IsMissing(err) || err == nil && removed && edit != nil {
			return Message{}, ErrNotFound
		}
		if err != nil || removed {
			return Message{}, err
		}
		if edit == nil {
			return Message{}, removeChatMessage(ctx, tx, channel, id)
		}
		result, err := tx.ExecContext(ctx, `UPDATE chat_messages SET edited_body = $1, edited_at = statement_timestamp()
			WHERE id = $2 AND COALESCE(edited_body, body) COLLATE "C" <> $1`, text, id)
		if err := topics.AdvanceOnChange(ctx, tx, HistoryTopic(channel.Scope, channel.Key), result, err); err != nil {
			return Message{}, err
		}
		return Read(ctx, tx, id)
	})
}

func removeChatMessage(ctx context.Context, tx *sql.Tx, channel Channel, id uint64) error {
	result, err := tx.ExecContext(ctx, `UPDATE chat_messages SET removed_at = statement_timestamp() WHERE id = $1 AND removed_at IS NULL`, id)
	return topics.AdvanceOnChange(ctx, tx, HistoryTopic(channel.Scope, channel.Key), result, err)
}

func Cursor(channel Channel, id uint64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(HistoryTopic(channel.Scope, channel.Key) + ":" + strconv.FormatUint(id, 10)))
}

func chatCursorID(channel Channel, value string) (uint64, error) {
	if value == "" {
		return 0, nil
	}
	if len(value) > 256 {
		return 0, ErrInvalid
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	rest, ok := strings.CutPrefix(string(data), HistoryTopic(channel.Scope, channel.Key)+":")
	if err != nil || !ok {
		return 0, ErrInvalid
	}
	id, err := strconv.ParseUint(rest, 10, 64)
	if err != nil {
		return 0, ErrInvalid
	}
	return id, nil
}

func (s Repository) History(ctx context.Context, account string, channel Channel, before, after string, limit int) (Page, error) {
	if err := CheckAccess(ctx, s.db, account, channel); err != nil {
		return Page{}, err
	}
	if before != "" && after != "" || limit < 1 || limit > 100 {
		return Page{}, ErrInvalid
	}
	value, comparison, direction := before, "<", "DESC"
	if before == "" {
		value, comparison = after, ">"
		if after != "" {
			direction = "ASC"
		}
	}
	anchor, err := chatCursorID(channel, value)
	if err != nil {
		return Page{}, err
	}
	// Message IDs are generated BIGINTs; v1 cursors may contain any uint64.
	sqlAnchor := min(anchor, uint64(math.MaxInt64))
	if anchor > math.MaxInt64 && before != "" {
		comparison = "<="
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+Columns+` FROM chat_messages m JOIN accounts a ON a.id = m.sender_id
		WHERE m.scope = $2 AND m.channel_key = $3 AND m.id `+comparison+` $4 AND m.removed_at IS NULL AND `+notBlockedSQL+
		` ORDER BY m.id `+direction+` LIMIT $5`, account, channel.Scope, channel.Key, sqlAnchor, limit+1)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	page := Page{Messages: make([]Message, 0, limit)}
	for rows.Next() {
		message, err := Scan(rows)
		if err != nil {
			return Page{}, err
		}
		page.Messages = append(page.Messages, message)
	}
	if err := rows.Err(); err != nil {
		return Page{}, err
	}
	more := len(page.Messages) > limit
	if more {
		page.Messages = page.Messages[:limit]
	}
	if after == "" {
		slices.Reverse(page.Messages)
	}
	page.Newer = Cursor(channel, anchor)
	if len(page.Messages) != 0 {
		page.Newer = Cursor(channel, page.Messages[len(page.Messages)-1].ID)
		if after == "" && more || after != "" && anchor != 0 {
			page.Older = Cursor(channel, page.Messages[0].ID)
		}
	}
	return page, nil
}

func CheckAccess(ctx context.Context, db rowQuery, account string, channel Channel) error {
	if channel.Scope == "guild" {
		_, err := guilds.Role(ctx, db, channel.Key, account)
		if errors.Is(err, guilds.ErrForbidden) {
			return ErrForbidden
		}
		return err
	}
	if channel.Peer == "" {
		return nil
	}
	first, second := min(account, channel.Peer), max(account, channel.Peer)
	if err := relationships.RequireUnblocked(ctx, db, first, second); err != nil {
		if errors.Is(err, relationships.ErrBlocked) {
			return ErrForbidden
		}
		return err
	}
	friend, err := relationships.IsFriend(ctx, db, first, second)
	if err == nil && !friend {
		return ErrForbidden
	}
	return err
}

func checkChatMutationAccess(ctx context.Context, tx *sql.Tx, account string, channel Channel) error {
	if channel.Scope != "guild" {
		return CheckAccess(ctx, tx, account, channel)
	}
	// An in-flight chat write must finish before membership is removed.
	var role string
	err := tx.QueryRowContext(ctx, `SELECT member_role FROM guild_members WHERE guild_id = $1 AND account_id = $2 FOR SHARE`,
		channel.Key, account).Scan(&role)
	if postgres.IsMissing(err) {
		return ErrForbidden
	}
	return err
}
