package backend

import (
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
)

func TestPostgresAccountSegmentDirectoryAcrossHosts(t *testing.T) {
	writer, reader, ctx := testPostgresStore(t), testPostgresStore(t), t.Context()
	prefix := "segment-" + rand.Text()
	selected := configs.SegmentDefinition{ID: prefix, Description: "Recent fixture players",
		Predicate: "a.id LIKE '" + prefix + "%' AND a.display_name = 'Eligible' AND a.created_at > segment_time.as_of - interval '1 day'"}
	empty := configs.SegmentDefinition{ID: prefix + "-empty", Description: "Empty directory", Predicate: "FALSE"}
	for _, store := range []*Store{writer, reader} {
		if err := store.Configs.RegisterSegments(ctx, []configs.SegmentDefinition{empty, selected}); err != nil {
			t.Fatal(err)
		}
	}
	catalog := reader.Configs.ListSegments()
	if !slices.Equal(catalog, []configs.SegmentInfo{{ID: selected.ID, Description: selected.Description}, {ID: empty.ID, Description: empty.Description}}) {
		t.Fatalf("segment catalog: %+v", catalog)
	}
	seed := func(suffix, name, role string, hoursAgo int) string {
		t.Helper()
		id := prefix + suffix
		if _, err := writer.db.ExecContext(ctx, `INSERT INTO accounts (id,username,display_name,role,password_hash,created_at)
			VALUES ($1,$2,$3,$4,''::bytea,statement_timestamp() - $5::int * interval '1 hour')`,
			id, strings.ToLower(rand.Text()), name, role, hoursAgo); err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := seed("-1", "Eligible", "player", 1)
	second := seed("-3", "Eligible", "player", 1)
	third := seed("-5", "Eligible", "player", 1)
	changing := seed("-7", "Unselected", "player", 1)
	old := seed("-8", "Eligible", "player", 48)
	staff := seed("-9", "Eligible", "operator", 1)
	banned := seed("-ban", "Eligible", "player", 1)
	deleting := seed("-gone", "Eligible", "player", 1)
	if _, err := writer.db.ExecContext(ctx, `UPDATE accounts SET banned_until = statement_timestamp() + interval '1 hour' WHERE id = $1`, banned); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.db.ExecContext(ctx, `UPDATE accounts SET deletion_requested_at = statement_timestamp() WHERE id = $1`, deleting); err != nil {
		t.Fatal(err)
	}
	for account, want := range map[string]bool{first: true, changing: false, old: false, staff: false, banned: false, deleting: false} {
		if got, err := reader.Configs.SegmentContains(ctx, selected.ID, account); err != nil || got != want {
			t.Fatalf("segment membership for %s = %t (%v), want %t", account, got, err, want)
		}
	}
	if count, err := reader.Configs.SegmentCount(ctx, selected.ID); err != nil || count.Count != 3 || count.AsOf.IsZero() {
		t.Fatalf("initial count: %+v (%v)", count, err)
	}
	if count, err := reader.Configs.SegmentCount(ctx, empty.ID); err != nil || count.Count != 0 || count.AsOf.IsZero() {
		t.Fatalf("empty count: %+v (%v)", count, err)
	}
	if _, err := reader.Configs.SegmentCount(ctx, "absent-"+rand.Text()); !errors.Is(err, configs.ErrNotFound) {
		t.Fatalf("unknown segment: %v", err)
	}

	page, err := reader.Configs.SegmentMembers(ctx, selected.ID, "", 1)
	if err != nil || len(page.Members) != 1 || page.Members[0].ID != first || page.Next == "" || page.AsOf.IsZero() {
		t.Fatalf("first page: %+v (%v)", page, err)
	}
	start, cursor := page.AsOf, page.Next
	inserted := seed("-2", "Eligible", "player", 0)
	if _, err := writer.Configs.SegmentMembers(ctx, empty.ID, cursor, 1); !errors.Is(err, configs.ErrInvalid) {
		t.Fatalf("foreign cursor: %v", err)
	}
	page, err = writer.Configs.SegmentMembers(ctx, selected.ID, cursor, 1)
	if err != nil || len(page.Members) != 1 || page.Members[0].ID != second || page.Next == "" || !page.AsOf.Equal(start) {
		t.Fatalf("a later account crossed the temporal cutoff: %+v (%v)", page, err)
	}
	page, err = reader.Configs.SegmentMembers(ctx, selected.ID, page.Next, 1)
	if err != nil || len(page.Members) != 1 || page.Members[0].ID != third || page.Next != "" || !page.AsOf.Equal(start) {
		t.Fatalf("last page: %+v (%v)", page, err)
	}
	if _, err := writer.db.ExecContext(ctx, `UPDATE accounts SET display_name = 'Eligible' WHERE id = $1`, changing); err != nil {
		t.Fatal(err)
	}
	if member, err := reader.Configs.SegmentContains(ctx, selected.ID, changing); err != nil || !member {
		t.Fatalf("current account data did not change membership: %v", err)
	}
	var seen []string
	if err := reader.Configs.ForEachSegmentBatch(ctx, selected.ID, 2, func(batch []configs.SegmentMember) error {
		for _, member := range batch {
			seen = append(seen, member.ID)
		}
		return nil
	}); err != nil || !slices.Equal(seen, []string{first, inserted, second, third, changing}) {
		t.Fatalf("ordered batch traversal: %v (%v)", seen, err)
	}
	stopped := errors.New("stop after first page")
	if err := reader.Configs.ForEachSegmentBatch(ctx, selected.ID, 1, func([]configs.SegmentMember) error { return stopped }); !errors.Is(err, stopped) {
		t.Fatalf("batch returned %v after visitor failed", err)
	}
}

func TestPostgresAccountSegmentRegistrationRejectsDivergentRules(t *testing.T) {
	first, second, ctx := testPostgresStore(t), testPostgresStore(t), t.Context()
	id := "Z-" + rand.Text()
	existing := configs.SegmentDefinition{ID: id, Description: "Stable rule", Predicate: "a.guest"}
	if err := first.Configs.RegisterSegments(ctx, []configs.SegmentDefinition{existing}); err != nil {
		t.Fatal(err)
	}
	discard := configs.SegmentDefinition{ID: "A-" + rand.Text(), Predicate: "TRUE"}
	mismatch := existing
	mismatch.Predicate = "NOT a.guest"
	if err := second.Configs.RegisterSegments(ctx, []configs.SegmentDefinition{mismatch, discard}); !errors.Is(err, configs.ErrConflict) {
		t.Fatalf("divergent host registration: %v", err)
	}
	var persisted bool
	if err := first.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_segments WHERE id=$1)`, discard.ID).
		Scan(&persisted); err != nil || persisted || len(second.Configs.ListSegments()) != 0 {
		t.Fatalf("failed registration partially committed: durable %t, local %v (%v)", persisted, second.Configs.ListSegments(), err)
	}
	if err := second.Configs.RegisterSegments(ctx, []configs.SegmentDefinition{{ID: discard.ID, Predicate: "a.display_name"}}); err == nil {
		t.Fatal("non-boolean predicate passed validation")
	}
	if err := second.Configs.RegisterSegments(ctx, []configs.SegmentDefinition{existing}); err != nil {
		t.Fatal(err)
	}
	if second.Configs.ListSegments()[0] != (configs.SegmentInfo{ID: id, Description: existing.Description}) {
		t.Fatalf("wrong lookup definition: %+v", second.Configs.ListSegments())
	}
}
