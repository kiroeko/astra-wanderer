package backend

import (
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/seasons"
)

func TestPostgresCompetitionSeasonServiceAcrossHosts(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	mode := "season-" + rand.Text()
	start := time.Now().UTC().Truncate(time.Microsecond)
	boundary := start.Add(time.Hour)
	end := boundary.Add(time.Hour)

	type outcome struct {
		season seasons.Season
		err    error
	}
	results := make(chan outcome, 2)
	for _, host := range []*Store{first, second} {
		go func() {
			result, err := seasons.Create(ctx, host.db, mode, "  First season  ", start, boundary)
			results <- outcome{result, err}
		}()
	}
	a, b := <-results, <-results
	if a.err != nil {
		a, b = b, a
	}
	if a.err != nil || a.season.Name != "First season" || !errors.Is(b.err, seasons.ErrOverlap) {
		t.Fatalf("concurrent overlap check returned %+v and %+v", a, b)
	}

	next, err := seasons.Create(ctx, second.db, mode, "Second season", boundary, end)
	if err != nil {
		t.Fatal(err)
	}
	page, err := seasons.List(ctx, first.db, mode, "", 1)
	if err != nil || len(page.Seasons) != 1 || page.Seasons[0].ID != next.ID || page.NextAnchor != next.ID {
		t.Fatalf("first season page: %+v, %v", page, err)
	}
	page, err = seasons.List(ctx, second.db, mode, page.NextAnchor, 1)
	if err != nil || len(page.Seasons) != 1 || page.Seasons[0].ID != a.season.ID || page.NextAnchor != "" {
		t.Fatalf("second season page: %+v, %v", page, err)
	}
	if _, err := seasons.List(ctx, second.db, "another-mode", next.ID, 1); !errors.Is(err, seasons.ErrInvalid) {
		t.Fatalf("another mode accepted the anchor: %v", err)
	}
	if exists, err := seasons.Exists(ctx, second.db, "another-mode", next.ID); err != nil || exists {
		t.Fatalf("another mode found the season: %v, %v", exists, err)
	}

	tx, err := second.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, test := range []struct {
		at time.Time
		id string
	}{
		{start.Add(-time.Microsecond), ""},
		{start, a.season.ID},
		{boundary.Add(-time.Microsecond), a.season.ID},
		{boundary, next.ID},
		{end, ""},
	} {
		id, err := seasons.ActiveID(ctx, tx, mode, test.at)
		if err != nil || id != test.id {
			t.Fatalf("season at %v = %q, %v; want %q", test.at, id, err, test.id)
		}
	}
}
