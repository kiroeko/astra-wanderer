package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/analytics"
)

const (
	analyticsRetentionSQL  = `statement_timestamp() - INTERVAL '30 days'`
	analyticsOccurrenceSQL = `COALESCE(e.occurred_at, e.recorded_at)`
	roomCreatedAnalytics   = "room.created"
	roomRemovedAnalytics   = "room.removed"
	seatJoinedAnalytics    = "seat.joined"
	seatResumedAnalytics   = "seat.resumed"
	seatLeftAnalytics      = "seat.left"
)

// AnalyticsEvent is written by trusted Go code. Key identifies a single
// occurrence within Kind and must be stable when the producer retries.
// Properties is a JSON object, with no credentials or personal data.
type AnalyticsEvent struct {
	Kind       string          `json:"kind"`
	Key        string          `json:"key"`
	Mode       string          `json:"mode,omitempty"`
	Room       string          `json:"room,omitempty"`
	Account    string          `json:"account_id,omitempty"`
	Properties json.RawMessage `json:"properties"`
}

type AnalyticsRecord struct {
	AnalyticsEvent
	Source     string     `json:"source"`
	Sequence   string     `json:"sequence"`
	RecordedAt time.Time  `json:"recorded_at"`
	OccurredAt *time.Time `json:"occurred_at,omitempty"`
}

type AnalyticsQuery struct {
	Kind, Mode, Room, Source, Account string
	Order                             string // Empty uses insertion order. "occurred" uses event time.
	After                             string
	Limit                             int // Default 32, maximum 100.
}

type AnalyticsPage struct {
	Events     []AnalyticsRecord `json:"events"`
	NextCursor string            `json:"next_cursor,omitempty"`
}

func reservedAnalyticsKind(kind string) bool {
	return kind == roomCreatedAnalytics || kind == roomRemovedAnalytics || seatAnalyticsKind(kind)
}

func seatAnalyticsKind(kind string) bool {
	return kind == seatJoinedAnalytics || kind == seatResumedAnalytics || kind == seatLeftAnalytics
}

// RegisterAnalyticsKinds installs startup names durably. Identical names can
// be registered on multiple hosts. Room directory names are built in.
func (s *Store) RegisterAnalyticsKinds(ctx context.Context, names []string) error {
	if len(names) > 64 {
		return ErrInvalid
	}
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, duplicate := seen[name]; duplicate || !ValidKey(name, 64) || reservedAnalyticsKind(name) {
			return ErrInvalid
		}
		seen[name] = struct{}{}
	}
	if len(names) == 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO analytics_event_kinds (kind)
		SELECT unnest($1::varchar[]) ON CONFLICT (kind) DO NOTHING`, names)
	return err
}

// TrackAnalytics returns after the event commits. A repeat with the same
// metadata and JSONB value returns the original sequence while it is retained.
func (s *Store) TrackAnalytics(ctx context.Context, event AnalyticsEvent) (AnalyticsRecord, error) {
	if reservedAnalyticsKind(event.Kind) {
		return AnalyticsRecord{}, ErrInvalid
	}
	return s.trackAnalytics(ctx, event)
}

const analyticsColumns = `kind, event_key, COALESCE(mode_key, ''), COALESCE(room_id, ''),
	COALESCE(account_id, ''), properties, source, sequence::text, recorded_at, occurred_at`

func scanAnalytics(row rowScanner) (AnalyticsRecord, error) {
	var record AnalyticsRecord
	var properties []byte
	err := row.Scan(&record.Kind, &record.Key, &record.Mode, &record.Room, &record.Account,
		&properties, &record.Source, &record.Sequence, &record.RecordedAt, &record.OccurredAt)
	record.Properties = properties
	return record, err
}

func (s *Store) trackAnalytics(ctx context.Context, event AnalyticsEvent) (AnalyticsRecord, error) {
	if !ValidKey(event.Kind, 64) || !ValidKey(event.Key, 96) ||
		(event.Mode != "" && !ValidKey(event.Mode, 64)) || (event.Room != "" && !ValidKey(event.Room, 64)) ||
		(event.Account != "" && !validOperatorID(event.Account)) {
		return AnalyticsRecord{}, ErrInvalid
	}
	properties, err := analytics.NormalizeProperties(event.Properties)
	if err != nil {
		return AnalyticsRecord{}, err
	}
	// The conflict clause serializes duplicate retries across hosts. JSONB
	// equality makes differences in formatting and field order immaterial.
	const query = `INSERT INTO analytics_events (kind, event_key, mode_key, room_id, account_id, properties)
		VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), NULLIF($5, ''), $6::jsonb)
		ON CONFLICT (kind, event_key) WHERE source = 'server' DO UPDATE SET event_key = EXCLUDED.event_key
		WHERE (analytics_events.mode_key, analytics_events.room_id, analytics_events.account_id, analytics_events.properties)
			IS NOT DISTINCT FROM (EXCLUDED.mode_key, EXCLUDED.room_id, EXCLUDED.account_id, EXCLUDED.properties)
		RETURNING ` + analyticsColumns
	result, err := scanAnalytics(s.db.QueryRowContext(ctx, query, event.Kind, event.Key, event.Mode, event.Room, event.Account, string(properties)))
	switch SQLState(err) {
	case "23503":
		return AnalyticsRecord{}, ErrNotFound
	case "22P02", "22P05", "22003", "23514":
		return AnalyticsRecord{}, ErrInvalid
	}
	if IsMissing(err) {
		return AnalyticsRecord{}, ErrConflict
	}
	return result, err
}

// ReadAnalytics returns retained events. Cursors are bound to the filters
// and the selected chronology.
func (s *Store) ReadAnalytics(ctx context.Context, request AnalyticsQuery) (AnalyticsPage, error) {
	if request.Limit == 0 {
		request.Limit = 32
	}
	if request.Limit < 1 || request.Limit > 100 || (request.Kind != "" && !ValidKey(request.Kind, 64)) ||
		(request.Mode != "" && !ValidKey(request.Mode, 64)) || (request.Room != "" && !ValidKey(request.Room, 64)) ||
		(request.Account != "" && !validOperatorID(request.Account)) ||
		(request.Source != "" && request.Source != analytics.SourceClient && request.Source != analytics.SourceServer) ||
		(request.Order != "" && request.Order != "occurred") {
		return AnalyticsPage{}, ErrInvalid
	}
	scope := strings.Join([]string{"analytics", request.Kind, request.Mode, request.Room, request.Source, request.Account, request.Order}, ":")
	after, err := parseKeysetCursor(scope, request.After)
	if err != nil {
		return AnalyticsPage{}, err
	}
	query := `SELECT ` + analyticsColumns + ` FROM analytics_events AS e WHERE e.recorded_at > ` + analyticsRetentionSQL
	args := make([]any, 0, 8)
	if after != "" {
		clause, anchor, err := analyticsPageAnchor(after, request.Order)
		if err != nil {
			return AnalyticsPage{}, err
		}
		query += clause
		args = append(args, anchor...)
	}
	for _, filter := range []struct{ key, value string }{
		{"kind", request.Kind}, {"mode_key", request.Mode}, {"room_id", request.Room},
		{"source", request.Source}, {"account_id", request.Account},
	} {
		if filter.value != "" {
			args = append(args, filter.value)
			query += fmt.Sprintf(" AND e.%s = $%d", filter.key, len(args))
		}
	}
	query += " ORDER BY "
	if request.Order == "occurred" {
		query += analyticsOccurrenceSQL + " DESC, "
	}
	args = append(args, request.Limit+1)
	query += fmt.Sprintf("e.sequence DESC LIMIT $%d", len(args))
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return AnalyticsPage{}, err
	}
	defer rows.Close()
	page := AnalyticsPage{Events: make([]AnalyticsRecord, 0, request.Limit)}
	for rows.Next() {
		record, err := scanAnalytics(rows)
		if err != nil {
			return AnalyticsPage{}, err
		}
		if len(page.Events) == request.Limit {
			last := page.Events[len(page.Events)-1]
			anchor := last.Sequence
			if request.Order == "occurred" {
				at := last.RecordedAt
				if last.OccurredAt != nil {
					at = *last.OccurredAt
				}
				anchor = strconv.FormatInt(at.UnixMicro(), 10) + "." + anchor
			}
			page.NextCursor = keysetCursor(scope, anchor)
			break
		}
		page.Events = append(page.Events, record)
	}
	return page, rows.Err()
}

func analyticsPageAnchor(after, order string) (string, []any, error) {
	var occurred time.Time
	if order == "occurred" {
		rawTime, sequence, found := strings.Cut(after, ".")
		micros, err := strconv.ParseInt(rawTime, 10, 64)
		if !found || err != nil || strconv.FormatInt(micros, 10) != rawTime {
			return "", nil, ErrInvalid
		}
		occurred = time.UnixMicro(micros).UTC()
		if occurred.Year() < 1 || occurred.Year() > 9999 {
			return "", nil, ErrInvalid
		}
		after = sequence
	}
	before, err := strconv.ParseInt(after, 10, 64)
	if err != nil || before <= 0 || strconv.FormatInt(before, 10) != after {
		return "", nil, ErrInvalid
	}
	if order == "occurred" {
		return " AND (" + analyticsOccurrenceSQL + ", e.sequence) < ($1, $2)", []any{occurred, before}, nil
	}
	return " AND e.sequence < $1", []any{before}, nil
}

func (s *Store) pruneAnalytics(ctx context.Context) error {
	const batch = 512
	for range 32 {
		result, err := s.db.ExecContext(ctx, `DELETE FROM analytics_events WHERE sequence IN (
			SELECT sequence FROM analytics_events WHERE recorded_at <= `+analyticsRetentionSQL+`
			ORDER BY recorded_at, sequence LIMIT $1 FOR UPDATE SKIP LOCKED
		)`, batch)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil || count < batch {
			return err
		}
	}
	return nil
}

// RunAnalyticsMaintenance runs the bounded retention sweep off room loops.
func (a *API) RunAnalyticsMaintenance(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		work, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := a.store.pruneAnalytics(work)
		cancel()
		if err != nil && ctx.Err() == nil {
			a.logger.Warn("Analytics retention delayed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
