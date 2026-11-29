package backend

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
)

func TestPostgresScoreboardCursorFromRankAcrossHosts(t *testing.T) {
	writer, reader := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	setClock := testPostgresRankClock(t, ctx, writer, reader)
	boundary := time.Now().UTC().Truncate(time.Minute).Add(time.Minute)
	setClock(boundary.Add(-time.Second))
	owner := roomTestSession(t, ctx, writer, Player, "game")
	viewer := roomTestSession(t, ctx, writer, Player, "game")
	operator := roomTestSession(t, ctx, writer, Admin, "operator")
	firstHTTP := httptest.NewServer(newScoreboardHTTPTestAPI(t, writer, "rank-seek-first", nil))
	t.Cleanup(firstHTTP.Close)
	secondHTTP := httptest.NewServer(newScoreboardHTTPTestAPI(t, reader, "rank-seek-second", nil))
	t.Cleanup(secondHTTP.Close)
	request := func(host *httptest.Server, who Session, path string, code int, output any) {
		t.Helper()
		roomTestRequest(t, ctx, host, http.MethodGet, path, who.AccessToken, "", code, output)
	}

	scores := [][2]int64{{-scoring.MaxScore, scoring.MaxScore}, {scoring.MaxScore, -scoring.MaxScore}, {7, 0}, {7, 0}, {7, scoring.MaxScore}, {3, 0}}
	characters := make([]string, len(scores))
	for i := range characters {
		character, err := writer.CreateCharacter(ctx, owner.ID, fmt.Sprintf("Score %d", i), "test", []byte("{}"))
		if err != nil {
			t.Fatal(err)
		}
		characters[i] = character.ID
	}
	tie := slices.Clone(characters[2:4])
	slices.Sort(tie)
	for _, order := range []scoring.Order{scoring.Ascending, scoring.Descending} {
		t.Run(string(order), func(t *testing.T) {
			setClock(boundary.Add(-time.Second))
			definition := scoreboards.Definition{Key: "rank-cursor-" + rand.Text(), Name: "Rank cursor", Order: order, Rule: scoring.Replace, ResetSeconds: 60}
			board, err := writer.Scoreboards.Create(ctx, definition)
			if err != nil {
				t.Fatal(err)
			}
			key := board.Key
			const firstWindow = uint64(1)
			for i, score := range scores {
				if _, err := writer.Scoreboards.SubmitInWindow(ctx, board.ID, characters[i], fmt.Sprintf("seed-%d", i), firstWindow, score[0], score[1]); err != nil {
					t.Fatal(err)
				}
			}
			if removed, err := writer.Scoreboards.DeleteEntryInWindow(ctx, board.ID, characters[5], "hide-before-seek", firstWindow); !removed || err != nil {
				t.Fatalf("hide fixture score: %v %v", removed, err)
			}
			expected := []string{characters[0], tie[0], tie[1], characters[4], characters[1]}
			if order == scoring.Descending {
				expected = []string{characters[1], characters[4], tie[0], tie[1], characters[0]}
			}
			requestPath := "/v1/scoreboards/" + key
			for _, bad := range []string{"", "0", "-1", "10001", "9223372036854775808", "%ZZ", "1&from_rank=3", "1&window=1&window=2"} {
				request(firstHTTP, viewer, requestPath+"?from_rank="+bad, 400, nil)
			}
			request(firstHTTP, viewer, requestPath+"?from_rank=2&after=cursor", 400, nil)
			request(firstHTTP, viewer, requestPath+"?from_rank=2&after=&after=cursor", 400, nil)
			request(firstHTTP, viewer, requestPath+"?from_rank=10000", 404, nil)
			request(firstHTTP, viewer, requestPath+"?from_rank=2&window=2", 404, nil)
			request(firstHTTP, Session{}, requestPath+"?from_rank=2", 401, nil)
			request(firstHTTP, operator, requestPath+"?from_rank=2", 403, nil)
			otherOrder := board
			otherOrder.Order = scoring.Descending
			if order == scoring.Descending {
				otherOrder.Order = scoring.Ascending
			}
			wrongOrder := base64.RawURLEncoding.EncodeToString([]byte(
				fmt.Sprintf(`{"board":%q,"window":%d,"order":%q}`, otherOrder.ID, firstWindow, otherOrder.Order)))
			request(secondHTTP, viewer, requestPath+"?after="+wrongOrder, 400, nil)

			for rank := 1; rank <= len(expected)+1; rank++ {
				cursor, err := writer.Scoreboards.CursorFromRank(ctx, key, nil, int64(rank))
				if err != nil || cursor == "" {
					t.Fatalf("rank %d produced no scoped cursor: %q %v", rank, cursor, err)
				}
				throughStore, err := reader.Scoreboards.Entries(ctx, key, nil, cursor, 1)
				if err != nil {
					t.Fatal(err)
				}
				var throughHTTP scoreboards.Page
				request(firstHTTP, viewer, fmt.Sprintf("%s?from_rank=%d&limit=1", requestPath, rank), 200, &throughHTTP)
				if throughStore.Window.ID != firstWindow || throughHTTP.Window.ID != firstWindow ||
					throughHTTP.Next != throughStore.Next || len(throughHTTP.Entries) != len(throughStore.Entries) {
					t.Fatalf("rank %d scope mismatch: HTTP=%+v store=%+v", rank, throughHTTP, throughStore)
				}
				if rank > len(expected) {
					if len(throughStore.Entries) != 0 || throughStore.Next != "" {
						t.Fatalf("one-past-end cursor was not terminal: %+v", throughStore)
					}
					continue
				}
				entry := throughStore.Entries[0]
				entry.Revision = 0 // Public HTTP deliberately omits the operator revision.
				if !slices.Equal(throughHTTP.Entries, []scoreboards.Entry{entry}) || entry.ParticipantID != expected[rank-1] ||
					entry.Rank != uint64(rank) {
					t.Fatalf("rank %d expected character %s, got %+v / %+v", rank, expected[rank-1], entry, throughHTTP.Entries)
				}
				if (entry.ParticipantID == characters[0] && (entry.Score != -scoring.MaxScore || entry.Secondary != scoring.MaxScore)) ||
					(entry.ParticipantID == characters[1] && (entry.Score != scoring.MaxScore || entry.Secondary != -scoring.MaxScore)) {
					t.Fatalf("rank seek rounded exact signed score boundaries: %+v", entry)
				}
			}
			for _, invalidRank := range []int64{-1, 0} {
				if _, err := writer.Scoreboards.CursorFromRank(ctx, key, nil, invalidRank); !errors.Is(err, scoreboards.ErrInvalid) {
					t.Fatalf("rank %d: %v", invalidRank, err)
				}
			}
			if _, err := writer.Scoreboards.CursorFromRank(ctx, key, nil, int64(len(expected)+2)); !errors.Is(err, scoreboards.ErrNotFound) {
				t.Fatalf("rank without a predecessor was not rejected: %v", err)
			}

			var firstPage scoreboards.Page
			request(firstHTTP, viewer, requestPath+"?from_rank=2&limit=2", 200, &firstPage)
			if firstPage.Entries[0].Rank != 2 || firstPage.Entries[1].Rank != 3 || firstPage.Next == "" {
				t.Fatalf("rank seek did not return a regular continuation: %+v", firstPage)
			}
			trusted, err := writer.Scoreboards.CursorFromRank(ctx, key, nil, 2)
			if err != nil {
				t.Fatal(err)
			}
			if removed, err := writer.Scoreboards.DeleteEntryInWindow(ctx, board.ID, expected[0], "delete-anchor", firstWindow); !removed || err != nil {
				t.Fatalf("delete cursor predecessor: %v %v", removed, err)
			}
			setClock(boundary) // Cursor use crosses the real UTC boundary.
			if _, err := reader.Scoreboards.SubmitInWindow(ctx, board.ID, characters[5], "new-window", 2, 999, 0); err != nil {
				t.Fatal(err)
			}
			var old scoreboards.Page
			request(secondHTTP, viewer, requestPath+"?after="+trusted+"&limit=1", 200, &old)
			if old.Window.ID != firstWindow || !old.Window.Closed || len(old.Entries) != 1 ||
				old.Entries[0].ParticipantID != expected[1] || old.Entries[0].Rank != 1 {
				t.Fatalf("old cursor needed its deleted predecessor or leaked the active window: %+v", old)
			}
			request(secondHTTP, viewer, requestPath+"?after="+trusted+"&window=2", 400, nil)
			var continued scoreboards.Page
			request(secondHTTP, viewer, requestPath+"?after="+firstPage.Next, 200, &continued)
			if continued.Window.ID != firstWindow || len(continued.Entries) != 2 ||
				continued.Entries[0].ParticipantID != expected[3] || continued.Entries[0].Rank != 3 {
				t.Fatalf("issued page cursor did not continue from the closed matching window: %+v", continued)
			}
			window := firstWindow
			top, err := reader.Scoreboards.CursorFromRank(ctx, key, &window, 1)
			if err != nil || top == "" {
				t.Fatalf("rank one must pin a historical window: %q %v", top, err)
			}
			var topPage scoreboards.Page
			request(firstHTTP, viewer, requestPath+"?after="+top+"&limit=1", 200, &topPage)
			if topPage.Window.ID != window || topPage.Entries[0].ParticipantID != expected[1] {
				t.Fatalf("explicit top cursor leaked to the active window: %+v", topPage)
			}
			var current scoreboards.Page
			request(firstHTTP, viewer, requestPath+"?from_rank=1", 200, &current)
			if current.Window.ID != 2 || len(current.Entries) != 1 || current.Entries[0].ParticipantID != characters[5] {
				t.Fatalf("default rank seek did not use the new active window: %+v", current)
			}

			if err := writer.Scoreboards.Delete(ctx, board.ID); err != nil {
				t.Fatal(err)
			}
			rebuilt, err := writer.Scoreboards.Create(ctx, definition)
			if err != nil || rebuilt.ID == board.ID {
				t.Fatalf("recreate scoreboard: %+v %v", rebuilt, err)
			}
			request(secondHTTP, viewer, requestPath+"?after="+top, 400, nil)
			var empty scoreboards.Page
			request(secondHTTP, viewer, requestPath+"?from_rank=1", 200, &empty)
			if len(empty.Entries) != 0 || empty.Entries == nil || empty.Next != "" {
				t.Fatalf("rank one on an empty board did not return an empty page: %+v", empty)
			}
		})
	}
}
