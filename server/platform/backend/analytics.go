package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/jsondoc"
)

const (
	analyticsPropertyBytes = 4096
	analyticsRetentionSQL  = `statement_timestamp() - INTERVAL '30 days'`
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
	Sequence   string    `json:"sequence"`
	RecordedAt time.Time `json:"recorded_at"`
}

type AnalyticsQuery struct {
	Kind, Mode, Room string
	After            string
	Limit            int // Default 32, maximum 100.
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
	COALESCE(account_id, ''), properties, sequence::text, recorded_at`

func scanAnalytics(row rowScanner) (AnalyticsRecord, error) {
	var record AnalyticsRecord
	var properties []byte
	err := row.Scan(&record.Kind, &record.Key, &record.Mode, &record.Room, &record.Account,
		&properties, &record.Sequence, &record.RecordedAt)
	record.Properties = properties
	return record, err
}

func (s *Store) trackAnalytics(ctx context.Context, event AnalyticsEvent) (AnalyticsRecord, error) {
	if !ValidKey(event.Kind, 64) || !ValidKey(event.Key, 96) ||
		(event.Mode != "" && !ValidKey(event.Mode, 64)) || (event.Room != "" && !ValidKey(event.Room, 64)) ||
		(event.Account != "" && !validOperatorID(event.Account)) {
		return AnalyticsRecord{}, ErrInvalid
	}
	properties := bytes.TrimSpace(event.Properties)
	if len(event.Properties) == 0 {
		properties = []byte(`{}`)
	}
	if len(event.Properties) > analyticsPropertyBytes || len(properties) == 0 || properties[0] != '{' ||
		!utf8.Valid(properties) || !json.Valid(properties) || !jsondoc.ValidDepth(properties, 16) {
		return AnalyticsRecord{}, ErrInvalid
	}
	// The conflict clause serializes duplicate retries across hosts. JSONB
	// equality makes differences in formatting and field order immaterial.
	const query = `INSERT INTO analytics_events (kind, event_key, mode_key, room_id, account_id, properties)
		VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), NULLIF($5, ''), $6::jsonb)
		ON CONFLICT (kind, event_key) DO UPDATE SET event_key = EXCLUDED.event_key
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

// ReadAnalytics returns only retained records, newest stored sequence first.
// Cursors are scoped to the selected kind, mode and room.
func (s *Store) ReadAnalytics(ctx context.Context, request AnalyticsQuery) (AnalyticsPage, error) {
	if request.Limit == 0 {
		request.Limit = 32
	}
	if request.Limit < 1 || request.Limit > 100 || (request.Kind != "" && !ValidKey(request.Kind, 64)) ||
		(request.Mode != "" && !ValidKey(request.Mode, 64)) || (request.Room != "" && !ValidKey(request.Room, 64)) {
		return AnalyticsPage{}, ErrInvalid
	}
	scope := "analytics:" + request.Kind + ":" + request.Mode + ":" + request.Room
	after, err := parseKeysetCursor(scope, request.After)
	if err != nil {
		return AnalyticsPage{}, err
	}
	query := `SELECT ` + analyticsColumns + ` FROM analytics_events AS e WHERE e.recorded_at > ` + analyticsRetentionSQL
	args := make([]any, 0, 5)
	if after != "" {
		before, err := strconv.ParseInt(after, 10, 64)
		if err != nil || before <= 0 || strconv.FormatInt(before, 10) != after {
			return AnalyticsPage{}, ErrInvalid
		}
		args = append(args, before)
		query += ` AND e.sequence < $1`
	}
	for _, filter := range []struct{ key, value string }{{"kind", request.Kind}, {"mode_key", request.Mode}, {"room_id", request.Room}} {
		if filter.value != "" {
			args = append(args, filter.value)
			query += fmt.Sprintf(" AND e.%s = $%d", filter.key, len(args))
		}
	}
	args = append(args, request.Limit+1)
	query += fmt.Sprintf(" ORDER BY e.sequence DESC LIMIT $%d", len(args))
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
			page.NextCursor = keysetCursor(scope, page.Events[len(page.Events)-1].Sequence)
			break
		}
		page.Events = append(page.Events, record)
	}
	return page, rows.Err()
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
