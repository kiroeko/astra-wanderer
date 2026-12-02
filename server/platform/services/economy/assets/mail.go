package assets

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

type Attachment struct {
	Category  Category   `json:"category"`
	Key       string     `json:"key"`
	Quantity  uint64     `json:"quantity,string"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

type Mail struct {
	ID          int64        `json:"id,string"`
	Source      string       `json:"source"`
	SentAt      time.Time    `json:"sent_at"`
	Attachments []Attachment `json:"attachments"`
}

type MailClaim struct {
	RewardBundle
	Remaining []Attachment `json:"remaining"`
}

const mailLimit = 50
const attachmentLifetime = 30 * 24 * time.Hour

func (w Writer) queueMail(ctx context.Context, source string, attachments []Attachment) (int64, []Attachment, error) {
	var mail int64
	var sent time.Time
	err := w.tx.QueryRowContext(ctx, `INSERT INTO asset_mail (character_id,source) VALUES ($1,$2) RETURNING id,created_at`,
		w.character, source).Scan(&mail, &sent)
	if err != nil {
		return 0, nil, err
	}
	expires := sent.Add(attachmentLifetime).UTC()
	for i, line := range attachments {
		if line.Category != Currency && line.Category != Important {
			line.ExpiresAt = &expires
		}
		_, err := w.tx.ExecContext(ctx, `INSERT INTO asset_mail_lines (mail_id,category,asset_key,quantity,expires_at)
			VALUES ($1,$2,$3,$4::text::numeric,$5)`, mail, line.Category, line.Key, strconv.FormatUint(line.Quantity, 10), line.ExpiresAt)
		if err != nil {
			return 0, nil, err
		}
		attachments[i] = line
	}
	return mail, attachments, nil
}

func ReadMail(ctx context.Context, query inventoryReader, character string, before int64) ([]Mail, error) {
	rows, err := query.QueryContext(ctx, `WITH page AS (
		SELECT id,source,created_at FROM asset_mail WHERE character_id=$1 AND ($2::bigint=0 OR id<$2)
		ORDER BY id DESC LIMIT $3
	) SELECT m.id,m.source,m.created_at,l.category,l.asset_key,l.quantity::text,l.expires_at
	FROM page m LEFT JOIN asset_mail_lines l ON l.mail_id=m.id AND (l.expires_at IS NULL OR l.expires_at>statement_timestamp())
	ORDER BY m.id DESC,l.category,l.asset_key`, character, before, mailLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	mail := make([]Mail, 0)
	for rows.Next() {
		var message Mail
		var category, key, quantity sql.NullString
		var expires *time.Time
		if err := rows.Scan(&message.ID, &message.Source, &message.SentAt, &category, &key, &quantity, &expires); err != nil {
			return nil, err
		}
		if len(mail) == 0 || mail[len(mail)-1].ID != message.ID {
			message.SentAt = message.SentAt.UTC()
			message.Attachments = make([]Attachment, 0)
			mail = append(mail, message)
		}
		if category.Valid {
			amount, err := strconv.ParseUint(quantity.String, 10, 64)
			if err != nil {
				return nil, err
			}
			if expires != nil {
				instant := expires.UTC()
				expires = &instant
			}
			page := &mail[len(mail)-1]
			page.Attachments = append(page.Attachments, Attachment{Category: Category(category.String), Key: key.String, Quantity: amount, ExpiresAt: expires})
		}
	}
	return mail, rows.Err()
}

func (w Writer) ClaimMail(ctx context.Context, id int64, request string) (MailClaim, error) {
	const source = "mail-claim"
	if w.tx == nil || !w.shared || id <= 0 || !validReceipt(source, request) {
		return MailClaim{}, ErrInvalid
	}
	var claim MailClaim
	if found, err := w.readDelivery(ctx, source, request, id, &claim); err != nil || found {
		return claim, err
	}
	var now time.Time
	err := w.tx.QueryRowContext(ctx, `SELECT clock_timestamp() FROM asset_mail WHERE id=$1 AND character_id=$2 FOR UPDATE`, id, w.character).Scan(&now)
	if postgres.IsMissing(err) {
		return MailClaim{}, postgres.ErrNotFound
	}
	if err != nil {
		return MailClaim{}, err
	}
	lines, err := w.mailAttachments(ctx, id, now)
	if err != nil {
		return MailClaim{}, err
	}
	rules, err := w.inventoryRules(ctx)
	if err != nil {
		return MailClaim{}, err
	}
	claim.RewardBundle, claim.Remaining, err = w.receive(ctx, rules, GoldCurrency, source, request, lines, id)
	if err != nil {
		return MailClaim{}, err
	}
	if len(lines) > 0 && len(claim.Items)+len(claim.Currencies) == 0 {
		return MailClaim{}, ErrInventoryLimit
	}
	if _, err := w.tx.ExecContext(ctx, `DELETE FROM asset_mail_lines WHERE mail_id=$1`, id); err != nil {
		return MailClaim{}, err
	}
	for _, line := range claim.Remaining {
		_, err := w.tx.ExecContext(ctx, `INSERT INTO asset_mail_lines (mail_id,category,asset_key,quantity,expires_at)
			VALUES ($1,$2,$3,$4::text::numeric,$5)`, id, line.Category, line.Key, strconv.FormatUint(line.Quantity, 10), line.ExpiresAt)
		if err != nil {
			return MailClaim{}, err
		}
	}
	err = w.recordDelivery(ctx, source, request, id, claim)
	return claim, err
}

func (w Writer) mailAttachments(ctx context.Context, id int64, now time.Time) ([]Attachment, error) {
	rows, err := w.tx.QueryContext(ctx, `SELECT category,asset_key,quantity::text,expires_at FROM asset_mail_lines
		WHERE mail_id=$1 AND (expires_at IS NULL OR expires_at>$2) ORDER BY category,asset_key`, id, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lines []Attachment
	for rows.Next() {
		var line Attachment
		if err := rows.Scan(&line.Category, &line.Key, &line.Quantity, &line.ExpiresAt); err != nil {
			return nil, err
		}
		if line.ExpiresAt != nil {
			instant := line.ExpiresAt.UTC()
			line.ExpiresAt = &instant
		}
		lines = append(lines, line)
	}
	return lines, rows.Err()
}

var ErrMailHasAttachments = errors.New("mail still has unclaimed attachments")

func (w Writer) DeleteMail(ctx context.Context, id int64) error {
	if w.tx == nil || !w.shared || id <= 0 {
		return ErrInvalid
	}
	var pending bool
	err := w.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM asset_mail_lines l WHERE l.mail_id=m.id
		AND (l.expires_at IS NULL OR l.expires_at>statement_timestamp())) FROM asset_mail m WHERE m.id=$1 AND m.character_id=$2`, id, w.character).Scan(&pending)
	if postgres.IsMissing(err) {
		return postgres.ErrNotFound
	}
	if err != nil {
		return err
	}
	if pending {
		return ErrMailHasAttachments
	}
	_, err = w.tx.ExecContext(ctx, `DELETE FROM asset_mail WHERE character_id=$1 AND id=$2`, w.character, id)
	return err
}

func PruneExpiredMail(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `WITH expired AS (
		SELECT mail_id,category,asset_key FROM asset_mail_lines WHERE expires_at<=statement_timestamp()
		ORDER BY expires_at,mail_id LIMIT 1024 FOR UPDATE SKIP LOCKED
	) DELETE FROM asset_mail_lines l USING expired e
	WHERE (l.mail_id,l.category,l.asset_key)=(e.mail_id,e.category,e.asset_key)`)
	return err
}
