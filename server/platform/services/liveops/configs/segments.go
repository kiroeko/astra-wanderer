package configs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

const maxAccountSegments = 64

// SegmentDefinition is installed by trusted application code. Predicate is a
// PostgreSQL boolean expression over the account alias a and segment_time.as_of.
// It may query related data. A rule change requires a new ID so an existing
// release keeps its original audience definition on every host.
type SegmentDefinition struct {
	ID          string
	Description string
	Predicate   string
}

type SegmentInfo struct {
	ID          string `json:"id"`
	Description string `json:"description"`
}

type SegmentMember struct {
	ID          string    `json:"id"`
	DisplayName string    `json:"display_name"`
	CreatedAt   time.Time `json:"created_at"`
}

type SegmentCount struct {
	Count int64     `json:"count"`
	AsOf  time.Time `json:"as_of"`
}

type SegmentPage struct {
	Members []SegmentMember `json:"members"`
	Next    string          `json:"next,omitempty"`
	AsOf    time.Time       `json:"as_of"`
}

// Read visibility always uses the current deletion, role and ban state.
// The stable page time anchors temporal predicates and registration cutoff.
func segmentMembership(definition SegmentDefinition) string {
	return `a.role = 'player' AND a.deletion_requested_at IS NULL
		AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())
		AND a.created_at <= segment_time.as_of AND (` + definition.Predicate + `) IS TRUE`
}

func (s *Repository) RegisterSegments(ctx context.Context, definitions []SegmentDefinition) error {
	if len(definitions) == 0 {
		return nil
	}
	if len(definitions) > maxAccountSegments {
		return ErrInvalid
	}
	proposed := make(map[string]SegmentDefinition, len(definitions))
	for _, definition := range definitions {
		definition.Description = strings.TrimSpace(definition.Description)
		definition.Predicate = strings.TrimSpace(definition.Predicate)
		if !keys.Valid(definition.ID, 48) || !utf8.ValidString(definition.Description) ||
			utf8.RuneCountInString(definition.Description) > 240 || strings.ContainsRune(definition.Description, '\x00') ||
			len(definition.Predicate) == 0 || len(definition.Predicate) > 4096 || strings.ContainsRune(definition.Predicate, '\x00') {
			return ErrInvalid
		}
		if _, duplicate := proposed[definition.ID]; duplicate {
			return ErrInvalid
		}
		proposed[definition.ID] = definition
	}
	s.segmentMu.Lock()
	defer s.segmentMu.Unlock()
	next := make(map[string]SegmentDefinition, len(s.segments)+len(proposed))
	maps.Copy(next, s.segments)
	maps.Copy(next, proposed)
	if len(next) > maxAccountSegments {
		return ErrInvalid
	}
	_, err := inTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		for _, id := range slices.Sorted(maps.Keys(proposed)) {
			definition := proposed[id]
			hash := sha256.Sum256([]byte(definition.Predicate))
			// Plan the same predicate used by lookups. Missing application tables
			// and non-boolean rules fail startup before they can target a release.
			if _, err := tx.ExecContext(ctx, `EXPLAIN SELECT a.id FROM accounts a
				CROSS JOIN (SELECT statement_timestamp() AS as_of) segment_time
				WHERE `+segmentMembership(definition)); err != nil {
				return struct{}{}, fmt.Errorf("plan account segment %q: %w", id, err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO account_segments (id, description, rule_hash)
				VALUES ($1, $2, $3) ON CONFLICT (id) DO NOTHING`, id, definition.Description, hash[:]); err != nil {
				return struct{}{}, err
			}
			var savedHash []byte
			if err := tx.QueryRowContext(ctx, `SELECT description, rule_hash FROM account_segments WHERE id = $1`, id).
				Scan(&definition.Description, &savedHash); err != nil {
				return struct{}{}, err
			}
			if !bytes.Equal(savedHash, hash[:]) {
				return struct{}{}, fmt.Errorf("%w: a different rule is registered for account segment %q", ErrConflict, id)
			}
			next[id] = definition
		}
		return struct{}{}, nil
	})
	if err != nil {
		return err
	}
	s.segments = next
	s.segmentFilter = buildSegmentConfigFilter(next)
	return nil
}

func (s *Repository) ListSegments() []SegmentInfo {
	s.segmentMu.RLock()
	defer s.segmentMu.RUnlock()
	items := make([]SegmentInfo, 0, len(s.segments))
	for _, id := range slices.Sorted(maps.Keys(s.segments)) {
		items = append(items, SegmentInfo{ID: id, Description: s.segments[id].Description})
	}
	return items
}

func (s *Repository) segmentDefinition(id string) (SegmentDefinition, error) {
	if !keys.Valid(id, 48) {
		return SegmentDefinition{}, ErrInvalid
	}
	s.segmentMu.RLock()
	defer s.segmentMu.RUnlock()
	definition, ok := s.segments[id]
	if !ok {
		return SegmentDefinition{}, ErrNotFound
	}
	return definition, nil
}

func (s *Repository) segmentKnown(id string) bool {
	_, err := s.segmentDefinition(id)
	return err == nil
}

// Keep this predicate inside the release lookup so audience and release state
// share a single PostgreSQL snapshot. CASE evaluates only the matching rule.
func buildSegmentConfigFilter(definitions map[string]SegmentDefinition) string {
	if len(definitions) == 0 {
		return "segment_id IS NULL AND $4::varchar <> ''"
	}
	var query strings.Builder
	query.WriteString("CASE WHEN segment_id IS NULL THEN TRUE")
	for _, id := range slices.Sorted(maps.Keys(definitions)) {
		fmt.Fprintf(&query, ` WHEN segment_id = '%s' THEN EXISTS (SELECT 1 FROM accounts a
			CROSS JOIN (SELECT COALESCE($2::timestamptz, statement_timestamp()) AS as_of) segment_time
			WHERE a.id = $4 AND %s)`, id, segmentMembership(definitions[id]))
	}
	query.WriteString(" ELSE FALSE END")
	return query.String()
}

func (s *Repository) segmentConfigFilter() string {
	s.segmentMu.RLock()
	defer s.segmentMu.RUnlock()
	if s.segmentFilter == "" {
		return buildSegmentConfigFilter(nil)
	}
	return s.segmentFilter
}

func (s *Repository) SegmentCount(ctx context.Context, id string) (SegmentCount, error) {
	definition, err := s.segmentDefinition(id)
	if err != nil {
		return SegmentCount{}, err
	}
	var result SegmentCount
	err = s.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM accounts a WHERE `+segmentMembership(definition)+`),
		segment_time.as_of FROM (SELECT statement_timestamp() AS as_of) segment_time`).
		Scan(&result.Count, &result.AsOf)
	return result, err
}

func (s *Repository) SegmentContains(ctx context.Context, id, account string) (bool, error) {
	if !keys.Valid(account, 64) {
		return false, ErrInvalid
	}
	definition, err := s.segmentDefinition(id)
	if err != nil {
		return false, err
	}
	var member bool
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts a
		CROSS JOIN (SELECT statement_timestamp() AS as_of) segment_time
		WHERE a.id = $1 AND `+segmentMembership(definition)+`)`, account).Scan(&member)
	return member, err
}

func (s *Repository) SegmentMembers(ctx context.Context, id, after string, limit int) (SegmentPage, error) {
	if limit < 1 || limit > 100 {
		return SegmentPage{}, ErrInvalid
	}
	definition, err := s.segmentDefinition(id)
	if err != nil {
		return SegmentPage{}, err
	}
	last, at, err := parseSegmentCursor(id, after)
	if err != nil {
		return SegmentPage{}, err
	}
	if at.IsZero() {
		if err := s.db.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&at); err != nil {
			return SegmentPage{}, err
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT a.id, a.display_name, a.created_at FROM accounts a
		CROSS JOIN (SELECT $2::timestamptz AS as_of) segment_time
		WHERE a.id > $1 AND segment_time.as_of <= statement_timestamp()
		AND `+segmentMembership(definition)+` ORDER BY a.id LIMIT $3`, last, at, limit+1)
	if err != nil {
		return SegmentPage{}, err
	}
	defer rows.Close()
	page := SegmentPage{Members: make([]SegmentMember, 0, limit), AsOf: at}
	for rows.Next() {
		if len(page.Members) == limit {
			page.Next = segmentCursor(id, at, page.Members[limit-1].ID)
			break
		}
		var member SegmentMember
		if err := rows.Scan(&member.ID, &member.DisplayName, &member.CreatedAt); err != nil {
			return SegmentPage{}, err
		}
		page.Members = append(page.Members, member)
	}
	return page, rows.Err()
}

// ForEachSegmentBatch walks a bounded, ordered page at a time. The callback
// runs outside a database transaction. Later pages use current account rows
// with the initial temporal cutoff.
func (s *Repository) ForEachSegmentBatch(ctx context.Context, id string, limit int, visit func([]SegmentMember) error) error {
	if visit == nil {
		return ErrInvalid
	}
	after := ""
	for {
		page, err := s.SegmentMembers(ctx, id, after, limit)
		if err != nil {
			return err
		}
		if len(page.Members) > 0 {
			if err := visit(page.Members); err != nil {
				return err
			}
		}
		if page.Next == "" {
			return nil
		}
		after = page.Next
	}
}

func segmentCursor(id string, at time.Time, last string) string {
	stamp := strconv.FormatInt(at.UnixMicro(), 36)
	return stamp + "." + keys.EncodeCursor("account-segment:"+id+":"+stamp, last)
}

func parseSegmentCursor(id, after string) (string, time.Time, error) {
	if after == "" {
		return "", time.Time{}, nil
	}
	stamp, cursor, found := strings.Cut(after, ".")
	micros, err := strconv.ParseInt(stamp, 36, 64)
	if !found || len(cursor) == 0 || err != nil || micros <= 0 || strconv.FormatInt(micros, 36) != stamp {
		return "", time.Time{}, ErrInvalid
	}
	at := time.UnixMicro(micros).UTC()
	if at.Year() > 9999 {
		return "", time.Time{}, ErrInvalid
	}
	last, ok := keys.DecodeCursor("account-segment:"+id+":"+stamp, cursor, 64)
	if !ok {
		return "", time.Time{}, ErrInvalid
	}
	return last, at, nil
}
