package tournaments

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/schedule"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type SeriesDefinition struct {
	ScoringPolicy
	Key                string           `json:"key"`
	Mode               string           `json:"mode"`
	Name               string           `json:"name"`
	StartsAt           time.Time        `json:"starts_at"`
	EndsAt             *time.Time       `json:"ends_at,omitempty"`
	DurationSeconds    uint32           `json:"duration_seconds"`
	ResetSeconds       uint32           `json:"reset_seconds"`
	ResetOffsetSeconds uint32           `json:"reset_offset_seconds"`
	ResetCron          string           `json:"reset_cron"`
	MaxEntrants        uint32           `json:"max_entrants"`
	MaxAttempts        uint32           `json:"max_attempts"`
	RewardGold         int64            `json:"reward_gold"`
	RewardItem         assets.ItemStack `json:"reward_item"`
}

type Series struct {
	ID string `json:"id"`
	SeriesDefinition
}

type InstancesPage struct {
	Series     Series     `json:"series"`
	Instances  []Instance `json:"instances"`
	NextBefore *time.Time `json:"next_before,omitempty"`
}

const tournamentSeriesColumns = `id, series_key, mode_key, name, starts_at, ends_at, duration_seconds,
	reset_seconds, reset_offset_seconds, reset_cron, max_entrants, max_attempts, reward_gold, reward_item, reward_qty, next_starts_at, scoring, sort_order, score_rule`

type tournamentSeriesProgress struct {
	Series
	next *time.Time
}

func scanTournamentSeries(row rowScanner) (tournamentSeriesProgress, error) {
	var t tournamentSeriesProgress
	err := row.Scan(&t.ID, &t.Key, &t.Mode, &t.Name, &t.StartsAt, &t.EndsAt, &t.DurationSeconds,
		&t.ResetSeconds, &t.ResetOffsetSeconds, &t.ResetCron, &t.MaxEntrants, &t.MaxAttempts,
		&t.RewardGold, &t.RewardItem.Key, &t.RewardItem.Quantity, &t.next, &t.Scoring, &t.Order, &t.Rule)
	if isMissing(err) {
		return tournamentSeriesProgress{}, ErrNotFound
	}
	return t, err
}

var lastTournamentTime = time.Date(9999, time.December, 31, 23, 59, 59, 999999000, time.UTC)

func normalizeTournamentSeries(input SeriesDefinition) (SeriesDefinition, error) {
	var err error
	input.ScoringPolicy, err = input.ScoringPolicy.normalize()
	if err != nil {
		return SeriesDefinition{}, err
	}
	input.Name = strings.TrimSpace(input.Name)
	input.StartsAt = input.StartsAt.UTC().Truncate(time.Microsecond)
	if input.EndsAt != nil {
		end := input.EndsAt.UTC().Truncate(time.Microsecond)
		input.EndsAt = &end
		if !end.After(input.StartsAt) || end.After(lastTournamentTime) {
			return SeriesDefinition{}, ErrInvalid
		}
	}
	cron, err := schedule.NormalizeCron(input.ResetCron)
	if err != nil || !keys.Valid(input.Key, 64) || !keys.Valid(input.Mode, 64) || !keys.ValidDisplayName(input.Name) ||
		input.StartsAt.Year() < 1000 || !input.StartsAt.Before(lastTournamentTime) || input.DurationSeconds == 0 ||
		!validTournamentReward(input.RewardGold, input.RewardItem) {
		return SeriesDefinition{}, ErrInvalid
	}
	if cron == "" && input.ResetOffsetSeconds >= input.ResetSeconds ||
		cron != "" && (input.ResetSeconds != 0 || input.ResetOffsetSeconds != 0) {
		return SeriesDefinition{}, ErrInvalid
	}
	input.ResetCron = cron
	if _, err := input.nextAfter(input.StartsAt); err != nil {
		return SeriesDefinition{}, fmt.Errorf("%w: tournament has no next calendar reset: %v", ErrInvalid, err)
	}
	return input, nil
}

func sameTournamentSeries(a, b SeriesDefinition) bool {
	if !a.StartsAt.Equal(b.StartsAt) || (a.EndsAt == nil) != (b.EndsAt == nil) ||
		a.EndsAt != nil && !a.EndsAt.Equal(*b.EndsAt) {
		return false
	}
	a.StartsAt, b.StartsAt = time.Time{}, time.Time{}
	a.EndsAt, b.EndsAt = nil, nil
	return a == b
}

// CreateSeriesTx registers an immutable schedule. The same key and
// definition return the original series and leave the cursor undisturbed.
func CreateSeriesTx(ctx context.Context, tx *sql.Tx, input SeriesDefinition) (Series, bool, error) {
	input, err := normalizeTournamentSeries(input)
	if err != nil {
		return Series{}, false, err
	}
	id := rand.Text()
	if _, err := tx.ExecContext(ctx, `INSERT INTO tournament_series
			(id, series_key, mode_key, name, starts_at, ends_at, duration_seconds, reset_seconds, reset_offset_seconds,
			 reset_cron, max_entrants, max_attempts, reward_gold, reward_item, reward_qty, next_starts_at, scoring, sort_order, score_rule)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19) ON CONFLICT (series_key) DO UPDATE SET series_key = EXCLUDED.series_key`,
		id, input.Key, input.Mode, input.Name, input.StartsAt, input.EndsAt, input.DurationSeconds, input.ResetSeconds,
		input.ResetOffsetSeconds, input.ResetCron, input.MaxEntrants, input.MaxAttempts,
		input.RewardGold, input.RewardItem.Key, input.RewardItem.Quantity,
		input.StartsAt, input.Scoring, input.Order, input.Rule); err != nil {
		return Series{}, false, err
	}
	series, err := scanTournamentSeries(tx.QueryRowContext(ctx, `SELECT `+tournamentSeriesColumns+`
			FROM tournament_series WHERE series_key = $1`, input.Key))
	if err != nil {
		return Series{}, false, err
	}
	if !sameTournamentSeries(series.SeriesDefinition, input) {
		return Series{}, false, ErrConflict
	}
	if series.ID != id {
		return series.Series, false, nil
	}
	if err := advanceTournamentSeries(ctx, tx, series); err != nil {
		return Series{}, false, err
	}
	return series.Series, true, nil
}

func (t SeriesDefinition) nextAfter(start time.Time) (time.Time, error) {
	if t.ResetCron != "" {
		return schedule.NextCron(t.ResetCron, start)
	}
	width := int64(t.ResetSeconds)
	return time.Unix(schedule.BucketStart(start.Unix(), width, int64(t.ResetOffsetSeconds))+width, 0).UTC(), nil
}

func (t SeriesDefinition) hasOccurrence(start time.Time) bool {
	return start.Before(lastTournamentTime) && (t.EndsAt == nil || start.Before(*t.EndsAt))
}

func (t SeriesDefinition) occurrenceEnd(start, next time.Time) time.Time {
	end := start.Add(time.Duration(t.DurationSeconds) * time.Second)
	if next.Before(end) {
		end = next
	}
	if t.EndsAt != nil && t.EndsAt.Before(end) {
		end = *t.EndsAt
	}
	if lastTournamentTime.Before(end) {
		end = lastTournamentTime
	}
	return end
}

func (t SeriesDefinition) latestStart(now time.Time) (time.Time, error) {
	if now.Before(t.StartsAt) {
		return t.StartsAt, nil
	}
	if t.ResetCron != "" {
		previous, err := schedule.PreviousCron(t.ResetCron, now, true)
		if err != nil {
			return time.Time{}, err
		}
		if previous.After(t.StartsAt) {
			return previous, nil
		}
		return t.StartsAt, nil
	}
	start := time.Unix(schedule.BucketStart(now.Unix(), int64(t.ResetSeconds), int64(t.ResetOffsetSeconds)), 0).UTC()
	if start.Before(t.StartsAt) {
		return t.StartsAt, nil
	}
	return start, nil
}

func materializeTournament(ctx context.Context, tx *sql.Tx, s Series, start, next time.Time) error {
	if !s.hasOccurrence(start) {
		return nil
	}
	end := s.occurrenceEnd(start, next)
	_, err := tx.ExecContext(ctx, `INSERT INTO tournaments (id, series_id, mode_key, name, starts_at, ends_at,
		reward_gold, reward_item, reward_qty, max_entrants, max_attempts, scoring, sort_order, score_rule)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14) ON CONFLICT (series_id, starts_at) DO NOTHING`,
		rand.Text(), s.ID, s.Mode, s.Name, start, end, s.RewardGold, s.RewardItem.Key, s.RewardItem.Quantity, s.MaxEntrants, s.MaxAttempts, s.Scoring, s.Order, s.Rule)
	return err
}

// Keep replay bounded even for long outages and one-second schedules. The
// prioritized live and upcoming instances don't wait for the historical cursor.
func advanceTournamentSeries(ctx context.Context, tx *sql.Tx, s tournamentSeriesProgress) error {
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&now); err != nil {
		return err
	}
	if s.EndsAt == nil || now.Before(*s.EndsAt) {
		start, err := s.latestStart(now)
		if err != nil {
			return err
		}
		next, err := s.nextAfter(start)
		if err != nil {
			return err
		}
		if err := materializeTournament(ctx, tx, s.Series, start, next); err != nil {
			return err
		}
		if !start.After(now) && s.hasOccurrence(next) {
			after, err := s.nextAfter(next)
			if err != nil {
				return err
			}
			if err := materializeTournament(ctx, tx, s.Series, next, after); err != nil {
				return err
			}
		}
	}
	position := *s.next
	for i := 0; i < 8 && s.hasOccurrence(position) && !position.After(now); i++ {
		next, err := s.nextAfter(position)
		if err != nil {
			return err
		}
		if err := materializeTournament(ctx, tx, s.Series, position, next); err != nil {
			return err
		}
		position = next
	}
	var next *time.Time
	if s.hasOccurrence(position) {
		next = &position
	}
	_, err := tx.ExecContext(ctx, `UPDATE tournament_series SET next_starts_at = $1, last_scan_at = $2 WHERE id = $3`,
		next, now, s.ID)
	return err
}

func (s Repository) MaterializeDueSeries(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM tournament_series WHERE next_starts_at <= statement_timestamp()
		ORDER BY last_scan_at NULLS FIRST, next_starts_at, id LIMIT 16`)
	if err != nil {
		return err
	}
	ids, err := readIDs(rows)
	if err != nil {
		return err
	}
	var result error
	for _, id := range ids {
		_, err := inTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
			series, err := scanTournamentSeries(tx.QueryRowContext(ctx, `SELECT `+tournamentSeriesColumns+`
				FROM tournament_series WHERE id = $1 AND next_starts_at <= statement_timestamp() FOR UPDATE SKIP LOCKED`, id))
			if errors.Is(err, ErrNotFound) {
				return struct{}{}, nil
			}
			if err != nil {
				return struct{}{}, err
			}
			return struct{}{}, advanceTournamentSeries(ctx, tx, series)
		})
		if err != nil {
			result = errors.Join(result, fmt.Errorf("advance tournament series %s: %w", id, err))
		}
		if ctx.Err() != nil {
			break
		}
	}
	return result
}

func (s Repository) ListSeries(ctx context.Context, after string, limit int) ([]Series, error) {
	if after != "" && !keys.Valid(after, 64) || limit < 1 || limit > 100 {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+tournamentSeriesColumns+`
		FROM tournament_series WHERE series_key > $1 ORDER BY series_key LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]Series, 0, limit)
	for rows.Next() {
		series, err := scanTournamentSeries(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, series.Series)
	}
	return list, rows.Err()
}

func (s Repository) SeriesInstances(ctx context.Context, key string, before *time.Time, limit int) (InstancesPage, error) {
	if !keys.Valid(key, 64) || limit < 1 || limit > 100 {
		return InstancesPage{}, ErrInvalid
	}
	if before != nil {
		boundary := before.UTC()
		if boundary.Year() < 1000 || boundary.After(lastTournamentTime) {
			return InstancesPage{}, ErrInvalid
		}
		before = &boundary
	}
	series, err := scanTournamentSeries(s.db.QueryRowContext(ctx, `SELECT `+tournamentSeriesColumns+`
		FROM tournament_series WHERE series_key = $1`, key))
	if err != nil {
		return InstancesPage{}, err
	}
	query := `SELECT ` + tournamentColumns + ` FROM tournaments WHERE series_id = $1`
	args := []any{series.ID, limit + 1}
	if before != nil {
		query += ` AND starts_at < $3`
		args = append(args, *before)
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY starts_at DESC LIMIT $2`, args...)
	if err != nil {
		return InstancesPage{}, err
	}
	defer rows.Close()
	page := InstancesPage{Series: series.Series, Instances: make([]Instance, 0, limit)}
	for rows.Next() {
		if len(page.Instances) == limit {
			page.NextBefore = &page.Instances[limit-1].StartsAt
			break
		}
		instance, err := scanTournament(rows)
		if err != nil {
			return InstancesPage{}, err
		}
		page.Instances = append(page.Instances, instance)
	}
	return page, rows.Err()
}
