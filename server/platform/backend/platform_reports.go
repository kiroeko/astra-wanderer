package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const platformReportBatch = 1000

type PlatformReportProvider interface {
	PullPlatformSettlement(context.Context, time.Time) (PlatformSettlementPage, error)
}

type PlatformReportConfig struct {
	Provider     PlatformReportProvider
	StartAt      time.Time
	PollInterval time.Duration
}

func (c PlatformReportConfig) Validate() error { return c.validate() }

func (c PlatformReportConfig) validate() error {
	if c.Provider == nil {
		if !c.StartAt.IsZero() || c.PollInterval != 0 {
			return ErrInvalid
		}
		return nil
	}
	if c.PollInterval != 0 && (c.PollInterval < 15*time.Second || c.PollInterval > 24*time.Hour) ||
		!c.StartAt.IsZero() && (c.StartAt.Year() < 2000 || c.StartAt.After(time.Now())) {
		return ErrInvalid
	}
	return nil
}

func (c PlatformReportConfig) interval() time.Duration {
	if c.PollInterval == 0 {
		return time.Minute
	}
	return c.PollInterval
}

type PlatformSettlementPage struct {
	Entries []PlatformSettlementEntry
}

// PlatformSettlementEntry contains only merchant evidence needed for granting or
// revoking game entitlements. A merchant report never chooses an Astra character.
type PlatformSettlementEntry struct {
	TransactionID  string                         `json:"transaction_id"`
	OrderID        string                         `json:"order_id"`
	SubscriptionID string                         `json:"subscription_id"`
	Status         string                         `json:"source_status"`
	UpdatedAt      time.Time                      `json:"source_at"`
	Order          *VerifiedPlatformOrder         `json:"order,omitempty"`
	Payment        *VerifiedSubscriptionPayment   `json:"payment,omitempty"`
	Agreement      *VerifiedSubscriptionAgreement `json:"agreement,omitempty"`
	Unsupported    bool                           `json:"unsupported,omitempty"`
}

type platformReportClaim struct {
	token  string
	cursor time.Time
}

func (s *Store) claimPlatformReport(ctx context.Context, config PlatformConfig) (platformReportClaim, error) {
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
	if IsMissing(err) {
		return platformReportClaim{}, nil
	}
	return claim, err
}

func (s *Store) pullPlatformReport(ctx context.Context, config PlatformConfig) error {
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
		if len(page.Entries) > platformReportBatch {
			failure = "invalid_report"
		}
		for i := range page.Entries {
			entry := &page.Entries[i]
			entry.UpdatedAt = entry.UpdatedAt.UTC().Truncate(time.Microsecond)
			if !ValidKey(entry.TransactionID, 64) || !ValidKey(entry.Status, 64) ||
				entry.UpdatedAt.Year() < 2000 || entry.UpdatedAt.After(time.Now().Add(5*time.Minute)) ||
				entry.OrderID != "" && !ValidKey(entry.OrderID, 64) ||
				entry.SubscriptionID != "" && !ValidKey(entry.SubscriptionID, 64) {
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
		} else if len(page.Entries) == platformReportBatch {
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

func (s *Store) commitPlatformReport(ctx context.Context, provider, token string, cursor time.Time, delay time.Duration,
	failure string, entries []PlatformSettlementEntry) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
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
	entry   PlatformSettlementEntry
}

func (s *Store) claimPlatformReportEntry(ctx context.Context, provider string) (platformReportDelivery, error) {
	var delivery platformReportDelivery
	var raw []byte
	err := s.db.QueryRowContext(ctx, `WITH next AS (
		SELECT id FROM platform_report_entries WHERE provider_key=$1 AND state IN ('pending','open')
			AND retry_at <= statement_timestamp() ORDER BY retry_at,id LIMIT 1 FOR UPDATE SKIP LOCKED
		) UPDATE platform_report_entries e SET retry_at=statement_timestamp()+interval '45 seconds',
			attempts=e.attempts+1 FROM next WHERE e.id=next.id
		RETURNING e.id,e.attempts,e.evidence`, provider).Scan(&delivery.id, &delivery.attempt, &raw)
	if IsMissing(err) {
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

func (s *Store) applyPlatformReportEntry(ctx context.Context, config PlatformConfig, entry PlatformSettlementEntry) (string, error) {
	if entry.Payment != nil {
		payment := *entry.Payment
		plan := config.Subscriptions[payment.Product]
		if payment.PeriodEnd.IsZero() {
			product, retained, err := s.PlatformSubscriptionPlan(ctx, config.Key, payment.SubscriptionID)
			switch {
			case err == nil && product != payment.Product:
				return "evidence_mismatch", nil
			case err == nil:
				plan = retained
			case !errors.Is(err, ErrNotFound):
				return "", err
			}
			if !plan.Valid() {
				return "unsupported", nil
			}
			payment.PeriodEnd = plan.End(payment.PeriodStart)
		}
		_, err := s.ApplyPlatformSubscriptionPayment(ctx, config.Key, plan, payment)
		switch {
		case errors.Is(err, ErrSubscriptionOwnerUnavailable):
			return "owner_unavailable", nil
		case errors.Is(err, ErrConflict), errors.Is(err, ErrForbidden):
			return "evidence_mismatch", nil
		case errors.Is(err, ErrInvalid), errors.Is(err, ErrSubscriptionPlanUnavailable):
			return "unsupported", nil
		case err != nil:
			return "", err
		}
	}
	if entry.Agreement != nil {
		agreement := *entry.Agreement
		if agreement.Product == "" {
			product, _, err := s.PlatformSubscriptionPlan(ctx, config.Key, agreement.SubscriptionID)
			if errors.Is(err, ErrNotFound) {
				return "owner_unavailable", nil
			}
			if err != nil {
				return "", err
			}
			agreement.Product = product
		}
		_, err := s.ApplyPlatformSubscriptionAgreement(ctx, config.Key, config.Subscriptions[agreement.Product], agreement)
		switch {
		case errors.Is(err, ErrSubscriptionOwnerUnavailable):
			return "owner_unavailable", nil
		case errors.Is(err, ErrConflict), errors.Is(err, ErrForbidden):
			return "evidence_mismatch", nil
		case errors.Is(err, ErrInvalid), errors.Is(err, ErrSubscriptionPlanUnavailable):
			return "unsupported", nil
		case err != nil:
			return "", err
		}
	}
	if entry.Order != nil {
		out, err := s.ApplyPlatformOrderReport(ctx, config.Key, *entry.Order)
		if err != nil {
			return "", err
		}
		if out.Reversal != nil && out.Reversal.Status != reversalRecovered {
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

func (s *Store) deliverPlatformReport(ctx context.Context, config PlatformConfig) error {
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

func (a *API) runPlatformMaintenance(ctx context.Context, config PlatformConfig) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		a.maintainPlatform(ctx, config)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *API) maintainPlatform(ctx context.Context, config PlatformConfig) {
	run := func(label string, fn func(context.Context) error) {
		work, cancel := context.WithTimeout(ctx, 18*time.Second)
		defer cancel()
		if err := fn(work); err != nil && ctx.Err() == nil {
			a.logger.WarnContext(ctx, "Platform maintenance delayed", "provider", config.Key, "job", label)
		}
	}
	if config.Report.Provider != nil {
		run("pull_report", func(work context.Context) error { return a.store.pullPlatformReport(work, config) })
		run("reconcile_report", func(work context.Context) error { return a.store.deliverPlatformReport(work, config) })
	}
	if config.RefundRequester != nil {
		run("refund", func(work context.Context) error { return a.ProcessPlatformRefundRequests(work, config.Key) })
	}
	if config.AgreementProvider != nil {
		run("agreements", func(work context.Context) error { return a.RefreshDuePlatformSubscriptionAgreements(work, config.Key) })
	}
}
