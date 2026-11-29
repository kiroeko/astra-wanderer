package commerce

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/subscriptions"
)

type ReportSourceConfig struct {
	Key           string
	Report        ReportConfig
	Subscriptions map[string]subscriptions.Plan
}

type Reports struct {
	db        *sql.DB
	purchases *Purchases
}

func NewReports(db *sql.DB, purchases *Purchases) (*Reports, error) {
	if db == nil || purchases == nil || purchases.db != db {
		return nil, errors.New("settlement reports require the purchase service and its PostgreSQL pool")
	}
	return &Reports{db: db, purchases: purchases}, nil
}

const MaxReportEntries = 1000

type ReportProvider interface {
	PullPlatformSettlement(context.Context, time.Time) (SettlementPage, error)
}

type ReportConfig struct {
	Provider     ReportProvider
	StartAt      time.Time
	PollInterval time.Duration
}

func (c ReportConfig) Validate() error {
	if c.Provider == nil {
		if !c.StartAt.IsZero() || c.PollInterval != 0 {
			return postgres.ErrInvalid
		}
		return nil
	}
	if c.PollInterval != 0 && (c.PollInterval < 15*time.Second || c.PollInterval > 24*time.Hour) ||
		!c.StartAt.IsZero() && (c.StartAt.Year() < 2000 || c.StartAt.After(time.Now())) {
		return postgres.ErrInvalid
	}
	return nil
}

func (c ReportConfig) interval() time.Duration {
	if c.PollInterval == 0 {
		return time.Minute
	}
	return c.PollInterval
}

type SettlementPage struct {
	Entries []SettlementEntry
}

// SettlementEntry contains only merchant evidence needed for granting or
// revoking game entitlements. A merchant report never chooses an Astra character.
type SettlementEntry struct {
	TransactionID  string               `json:"transaction_id"`
	OrderID        string               `json:"order_id"`
	SubscriptionID string               `json:"subscription_id"`
	Status         string               `json:"source_status"`
	UpdatedAt      time.Time            `json:"source_at"`
	Order          *VerifiedOrder       `json:"order,omitempty"`
	Payment        *SubscriptionPayment `json:"payment,omitempty"`
	Agreement      *AgreementEvidence   `json:"agreement,omitempty"`
	Unsupported    bool                 `json:"unsupported,omitempty"`
}

type platformReportClaim struct {
	token  string
	cursor time.Time
}

func (s *Reports) claimPlatformReport(ctx context.Context, config ReportSourceConfig) (platformReportClaim, error) {
	start := config.Report.StartAt
	if start.IsZero() {
		start = time.Now().UTC().AddDate(0, 0, -30)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO platform_report_sources(provider_key,cursor_at) VALUES($1,$2)
		ON CONFLICT (provider_key) DO NOTHING`, config.Key, start.UTC().Truncate(time.Microsecond)); err != nil {
		return platformReportClaim{}, err
	}
	claim := platformReportClaim{token: rand.Text()}
	err := s.db.QueryRowContext(ctx, `UPDATE platform_report_sources SET claim=$2, lease_until=statement_timestamp()+interval '45 seconds',
		last_checked_at=statement_timestamp() WHERE provider_key=$1 AND lease_until <= statement_timestamp()
		AND next_poll_at <= statement_timestamp() RETURNING cursor_at`, config.Key, claim.token).Scan(&claim.cursor)
	if postgres.IsMissing(err) {
		return platformReportClaim{}, nil
	}
	return claim, err
}

func (s *Reports) Pull(ctx context.Context, config ReportSourceConfig) error {
	if config.Report.Provider == nil {
		return ErrUnavailable
	}
	claim, err := s.claimPlatformReport(ctx, config)
	if err != nil || claim.token == "" {
		return err
	}
	request, cancel := context.WithTimeout(ctx, 8*time.Second)
	page, fetchErr := config.Report.Provider.PullPlatformSettlement(request, claim.cursor)
	cancel()
	var failure string
	if fetchErr != nil {
		failure = "provider_unavailable"
	}
	next := claim.cursor
	if failure == "" {
		if len(page.Entries) > MaxReportEntries {
			failure = "invalid_report"
		}
		for i := range page.Entries {
			entry := &page.Entries[i]
			entry.UpdatedAt = entry.UpdatedAt.UTC().Truncate(time.Microsecond)
			if !keys.Valid(entry.TransactionID, 64) || !keys.Valid(entry.Status, 64) ||
				entry.UpdatedAt.Year() < 2000 || entry.UpdatedAt.After(time.Now().Add(5*time.Minute)) ||
				entry.OrderID != "" && !keys.Valid(entry.OrderID, 64) ||
				entry.SubscriptionID != "" && !keys.Valid(entry.SubscriptionID, 64) {
				failure = "invalid_report"
				break
			}
			if entry.UpdatedAt.After(next) {
				next = entry.UpdatedAt
			}
		}
	}
	interval := config.Report.interval()
	if failure == "" {
		if next.After(claim.cursor) {
			interval = 2 * time.Second
		} else if len(page.Entries) == MaxReportEntries {
			// The provider only offers a time cursor. Retain the boundary when a
			// complete page does not advance it and surface the condition.
			failure = "cursor_blocked"
		}
	}
	if failure != "" && failure != "cursor_blocked" {
		page.Entries = nil
		next = claim.cursor
	}
	return s.commitPlatformReport(ctx, config.Key, claim.token, next, interval, failure, page.Entries)
}

func (s *Reports) commitPlatformReport(ctx context.Context, provider, token string, cursor time.Time, delay time.Duration,
	failure string, entries []SettlementEntry) error {
	_, err := postgres.InTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		result, err := tx.ExecContext(ctx, `UPDATE platform_report_sources SET cursor_at=$3, last_error=$4,
			last_success_at=CASE WHEN $4='' THEN statement_timestamp() ELSE last_success_at END,
			next_poll_at=statement_timestamp()+$5*interval '1 millisecond', claim='', lease_until='-infinity'
			WHERE provider_key=$1 AND claim=$2 AND lease_until > statement_timestamp()`, provider, token, cursor, failure, delay.Milliseconds())
		if err != nil {
			return struct{}{}, err
		}
		rows, err := result.RowsAffected()
		if err != nil || rows != 1 || len(entries) == 0 {
			return struct{}{}, err
		}
		body, err := json.Marshal(entries)
		if err != nil {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO platform_report_entries
			(provider_key,transaction_id,order_id,subscription_id,source_status,source_at,evidence_hash,evidence)
			SELECT $1, e->>'transaction_id',e->>'order_id',e->>'subscription_id',e->>'source_status',
				(e->>'source_at')::timestamptz, sha256(convert_to(e::text,'UTF8')), e
			FROM jsonb_array_elements($2::jsonb) e
			ON CONFLICT (provider_key,transaction_id,source_at,source_status,evidence_hash) DO NOTHING`, provider, body)
		return struct{}{}, err
	})
	return err
}

type platformReportDelivery struct {
	id      int64
	attempt int
	entry   SettlementEntry
}

func (s *Reports) claimPlatformReportEntry(ctx context.Context, provider string) (platformReportDelivery, error) {
	var delivery platformReportDelivery
	var raw []byte
	err := s.db.QueryRowContext(ctx, `WITH next AS (
		SELECT id FROM platform_report_entries WHERE provider_key=$1 AND state IN ('pending','open')
			AND retry_at <= statement_timestamp() ORDER BY retry_at,id LIMIT 1 FOR UPDATE SKIP LOCKED
		) UPDATE platform_report_entries e SET retry_at=statement_timestamp()+interval '45 seconds',
			attempts=e.attempts+1 FROM next WHERE e.id=next.id
		RETURNING e.id,e.attempts,e.evidence`, provider).Scan(&delivery.id, &delivery.attempt, &raw)
	if postgres.IsMissing(err) {
		return platformReportDelivery{}, nil
	}
	if err != nil {
		return platformReportDelivery{}, err
	}
	if err := json.Unmarshal(raw, &delivery.entry); err != nil {
		return platformReportDelivery{}, err
	}
	return delivery, nil
}

func (s *Reports) applyPlatformReportEntry(ctx context.Context, config ReportSourceConfig, entry SettlementEntry) (string, error) {
	if entry.Payment != nil {
		issue, err := subscriptions.ApplyReportedPayment(ctx, s.db, config.Key, config.Subscriptions, entry.Payment.evidence())
		if issue != "" || err != nil {
			return issue, SubscriptionError(err)
		}
	}
	if entry.Agreement != nil {
		issue, err := subscriptions.ApplyReportedAgreement(ctx, s.db, config.Key, config.Subscriptions, *entry.Agreement)
		if issue != "" || err != nil {
			return issue, SubscriptionError(err)
		}
	}
	if entry.Order != nil {
		out, err := s.purchases.ApplyOrderReport(ctx, config.Key, *entry.Order)
		if err != nil {
			return "", err
		}
		if out.Reversal != nil && out.Reversal.Status != ReversalRecovered {
			return out.Reversal.Status, nil
		}
		switch out.Outcome {
		case "unfulfilled":
			return "unfulfilled", nil
		case "mismatch":
			return "evidence_mismatch", nil
		}
	}
	if entry.Unsupported {
		return "unsupported", nil
	}
	return "applied", nil
}

func (s *Reports) Deliver(ctx context.Context, config ReportSourceConfig) error {
	for range 32 {
		delivery, err := s.claimPlatformReportEntry(ctx, config.Key)
		if err != nil || delivery.id == 0 {
			return err
		}
		outcome, applyErr := s.applyPlatformReportEntry(ctx, config, delivery.entry)
		state := "open"
		var wait time.Duration
		switch outcome {
		case "applied":
			state = "resolved"
		case "owner_unavailable", "insufficient_assets", "unfulfilled":
			wait = time.Hour
		}
		if applyErr != nil {
			state, outcome, wait = "pending", "pending", time.Minute
		}
		if _, err := s.db.ExecContext(ctx, `WITH completed AS (
			UPDATE platform_report_entries SET state=$3,outcome=$4,was_issue=was_issue OR $3='open',
				updated_at=statement_timestamp(),
				retry_at=CASE WHEN $5=0 THEN 'infinity'::timestamptz ELSE statement_timestamp()+$5*interval '1 millisecond' END
			WHERE id=$1 AND attempts=$2 RETURNING id,provider_key,transaction_id,source_at,source_status,outcome
		) UPDATE platform_report_entries previous SET state='resolved',outcome='superseded',retry_at='infinity',
			updated_at=statement_timestamp(),attempts=previous.attempts+1
			FROM completed current WHERE current.outcome='applied' AND previous.state='open'
				AND previous.provider_key=current.provider_key AND previous.transaction_id=current.transaction_id
				AND previous.source_at <= current.source_at AND previous.id <> current.id
				AND (previous.outcome='unfulfilled' OR (previous.outcome='unsupported'
					AND previous.source_at=current.source_at AND previous.source_status=current.source_status))`,
			delivery.id, delivery.attempt, state, outcome, wait.Milliseconds()); err != nil {
			return err
		}
		if applyErr != nil {
			return applyErr
		}
	}
	return nil
}
