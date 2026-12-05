package assets

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

type Attachment struct {
	Category Category `json:"category"`
	Key      string   `json:"key"`
	Quantity uint64   `json:"quantity,string"`
}

type Mail struct {
	ID     int64  `json:"id,string"`
	Source string `json:"source"`
	MailText
	SentAt      time.Time    `json:"sent_at"`
	ExpiresAt   *time.Time   `json:"expires_at,omitempty"`
	Attachments []Attachment `json:"attachments"`
}

type MailText struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

func (text MailText) normalized() MailText {
	return MailText{Title: strings.TrimSpace(text.Title), Body: strings.TrimSpace(strings.ReplaceAll(text.Body, "\r\n", "\n"))}
}

func (text MailText) valid() bool {
	return text == text.normalized() && text.Title != "" && text.Body != "" && utf8.ValidString(text.Title) && utf8.ValidString(text.Body) &&
		utf8.RuneCountInString(text.Title) <= 100 && utf8.RuneCountInString(text.Body) <= 2000 &&
		!strings.ContainsFunc(text.Title, unicode.IsControl) &&
		!strings.ContainsFunc(text.Body, func(r rune) bool { return r != '\n' && r != '\t' && unicode.IsControl(r) })
}

const mailLimit = 50
const attachmentLifetime = 30 * 24 * time.Hour

func permanentAttachment(category Category, rarity int) bool {
	return category == Currency || category == Important || category.equipment() && rarity == 5
}

func (message Mail) valid() bool {
	if message.ID <= 0 || message.SentAt.IsZero() || !validLedgerKey(message.Source, 16) || !message.MailText.valid() ||
		len(message.Attachments) > 128+MaxWalletCurrencies ||
		message.ExpiresAt != nil && !message.ExpiresAt.Equal(message.SentAt.Add(attachmentLifetime)) {
		return false
	}
	seen := make(map[[2]string]bool, len(message.Attachments))
	for _, line := range message.Attachments {
		key := [2]string{string(line.Category), line.Key}
		if !keys.Valid(line.Key, 64) || line.Quantity == 0 || seen[key] {
			return false
		}
		seen[key] = true
		switch line.Category {
		case Currency, Important:
			if message.ExpiresAt != nil || line.Category == Important && line.Quantity != 1 {
				return false
			}
		case Material, Food:
			if message.ExpiresAt == nil || line.Quantity > StackLimit {
				return false
			}
		case LightCone, Relic:
			if line.Quantity > MaxWalletBalance {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (w Writer) queueRewardMail(ctx context.Context, rules InventoryRules, source string, text *MailText, lines []Attachment) ([]Mail, error) {
	content := rules.MailTemplates[source]
	if text != nil {
		content = *text
	} else if content == (MailText{}) {
		content = MailText{Title: "Reward delivery", Body: "Your reward is available in the attachments."}
	}
	var longTerm, temporary []Attachment
	for _, line := range lines {
		if permanentAttachment(line.Category, rules.Definition(line.Key).Rarity) {
			longTerm = append(longTerm, line)
		} else {
			temporary = append(temporary, line)
		}
	}
	var messages []Mail
	for index, attachments := range [][]Attachment{temporary, longTerm} {
		if len(attachments) == 0 {
			continue
		}
		message := Mail{Source: source, MailText: content, Attachments: attachments}
		if err := w.tx.QueryRowContext(ctx, `INSERT INTO asset_mail (character_id,source,title,body,expires_at)
			VALUES ($1,$2,$3,$4,CASE WHEN $5::boolean THEN statement_timestamp()+interval '720 hours' END)
			RETURNING id,created_at,expires_at`, w.character, source, content.Title, content.Body, index == 0).Scan(&message.ID, &message.SentAt, &message.ExpiresAt); err != nil {
			return nil, err
		}
		message.useUTC()
		if err := w.insertAttachments(ctx, message.ID, attachments); err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	return messages, nil
}

func (w Writer) insertAttachments(ctx context.Context, mail int64, lines []Attachment) error {
	for _, line := range lines {
		if _, err := w.tx.ExecContext(ctx, `INSERT INTO asset_mail_lines (mail_id,category,asset_key,quantity)
			VALUES ($1,$2,$3,$4::text::numeric)`, mail, line.Category, line.Key, strconv.FormatUint(line.Quantity, 10)); err != nil {
			return err
		}
	}
	return nil
}

func (message *Mail) useUTC() {
	message.SentAt = message.SentAt.UTC()
	if message.ExpiresAt != nil {
		expires := message.ExpiresAt.UTC()
		message.ExpiresAt = &expires
	}
}

func ReadMail(ctx context.Context, query inventoryReader, character string, before int64) ([]Mail, error) {
	rows, err := query.QueryContext(ctx, `WITH page AS (
		SELECT id,source,title,body,created_at,expires_at FROM asset_mail WHERE character_id=$1 AND ($2::bigint=0 OR id<$2)
		ORDER BY id DESC LIMIT $3
	) SELECT m.id,m.source,m.title,m.body,m.created_at,m.expires_at,l.category,l.asset_key,l.quantity::text
	FROM page m LEFT JOIN asset_mail_lines l ON l.mail_id=m.id AND (m.expires_at IS NULL OR m.expires_at>statement_timestamp())
	ORDER BY m.id DESC,l.category,l.asset_key`, character, before, mailLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	mail := make([]Mail, 0)
	for rows.Next() {
		var message Mail
		var category, key, quantity sql.NullString
		if err := rows.Scan(&message.ID, &message.Source, &message.Title, &message.Body, &message.SentAt, &message.ExpiresAt, &category, &key, &quantity); err != nil {
			return nil, err
		}
		if len(mail) == 0 || mail[len(mail)-1].ID != message.ID {
			message.useUTC()
			message.Attachments = make([]Attachment, 0)
			mail = append(mail, message)
		}
		if category.Valid {
			amount, err := strconv.ParseUint(quantity.String, 10, 64)
			if err != nil {
				return nil, err
			}
			page := &mail[len(mail)-1]
			page.Attachments = append(page.Attachments, Attachment{Category: Category(category.String), Key: key.String, Quantity: amount})
		}
	}
	return mail, rows.Err()
}

func (w Writer) ClaimMail(ctx context.Context, id int64, request string) (RewardBundle, error) {
	const source = "mail-claim"
	if w.tx == nil || !w.shared || id <= 0 || !validReceipt(source, request) {
		return RewardBundle{}, ErrInvalid
	}
	var claim RewardBundle
	if found, err := w.readDelivery(ctx, source, request, id, &claim); err != nil || found {
		return claim, err
	}
	var expired bool
	err := w.tx.QueryRowContext(ctx, `SELECT COALESCE(expires_at<=clock_timestamp(),false)
		FROM asset_mail WHERE id=$1 AND character_id=$2 FOR UPDATE`, id, w.character).Scan(&expired)
	if postgres.IsMissing(err) {
		return RewardBundle{}, postgres.ErrNotFound
	}
	if err != nil {
		return RewardBundle{}, err
	}
	if !expired {
		lines, err := w.mailAttachments(ctx, id)
		if err != nil {
			return RewardBundle{}, err
		}
		rules, err := w.inventoryRules(ctx)
		if err != nil {
			return RewardBundle{}, err
		}
		plan, err := w.planReward(ctx, rules, GoldCurrency, lines, id)
		if err != nil {
			return RewardBundle{}, err
		}
		if err := w.applyReward(ctx, rules, source, request, plan); err != nil {
			return RewardBundle{}, err
		}
		claim = plan.bundle
	}
	if _, err := w.tx.ExecContext(ctx, `DELETE FROM asset_mail_lines WHERE mail_id=$1`, id); err != nil {
		return RewardBundle{}, err
	}
	err = w.recordDelivery(ctx, source, request, id, claim)
	return claim, err
}

func (w Writer) mailAttachments(ctx context.Context, id int64) ([]Attachment, error) {
	rows, err := w.tx.QueryContext(ctx, `SELECT category,asset_key,quantity::text FROM asset_mail_lines
		WHERE mail_id=$1 ORDER BY category,asset_key`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lines []Attachment
	for rows.Next() {
		var line Attachment
		if err := rows.Scan(&line.Category, &line.Key, &line.Quantity); err != nil {
			return nil, err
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
	err := w.tx.QueryRowContext(ctx, `SELECT (m.expires_at IS NULL OR m.expires_at>statement_timestamp())
		AND EXISTS(SELECT 1 FROM asset_mail_lines l WHERE l.mail_id=m.id)
		FROM asset_mail m WHERE m.id=$1 AND m.character_id=$2`, id, w.character).Scan(&pending)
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
		SELECT m.id FROM asset_mail m WHERE m.expires_at<=statement_timestamp()
		AND EXISTS(SELECT 1 FROM asset_mail_lines l WHERE l.mail_id=m.id)
		ORDER BY m.expires_at,m.id LIMIT 64 FOR UPDATE OF m SKIP LOCKED
	) DELETE FROM asset_mail_lines l USING expired e WHERE l.mail_id=e.id`)
	return err
}
