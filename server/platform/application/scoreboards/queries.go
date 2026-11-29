// Package scoreboards provides the ranking use cases shared by service adapters.
package scoreboards

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
)

type Reader interface {
	List(context.Context, string, int) (scoreboards.Directory, error)
	Entries(context.Context, string, *uint64, string, int) (scoreboards.Page, error)
	EntriesFromRank(context.Context, string, *uint64, int64, int) (scoreboards.Page, error)
	Around(context.Context, string, string, *uint64, int) (scoreboards.Page, error)
	Lookup(context.Context, string, *uint64, []string) (scoreboards.Page, error)
	Windows(context.Context, string, uint64, int) (scoreboards.WindowsPage, error)
}

type PageRequest struct {
	Cursor string
	Limit  int
}

type EntriesRequest struct {
	Board    string
	Window   *uint64
	FromRank int64
	PageRequest
}

// Queries can be used directly or decorated by the host's operation policies.
// Ranking data is public within the caller's authenticated player namespace.
type Queries struct {
	Directory func(context.Context, PageRequest) (scoreboards.Directory, error)
	Entries   func(context.Context, EntriesRequest) (scoreboards.Page, error)
	Around    func(context.Context, string, string, *uint64, int) (scoreboards.Page, error)
	Lookup    func(context.Context, string, *uint64, []string) (scoreboards.Page, error)
	Windows   func(context.Context, string, uint64, int) (scoreboards.WindowsPage, error)
}

func NewQueries(boards Reader) Queries {
	return Queries{
		Directory: func(ctx context.Context, page PageRequest) (scoreboards.Directory, error) {
			return boards.List(ctx, page.Cursor, page.Limit)
		},
		Entries: func(ctx context.Context, request EntriesRequest) (scoreboards.Page, error) {
			if request.FromRank != 0 {
				if request.Cursor != "" {
					return scoreboards.Page{}, scoreboards.ErrInvalid
				}
				return boards.EntriesFromRank(ctx, request.Board, request.Window, request.FromRank, request.Limit)
			}
			return boards.Entries(ctx, request.Board, request.Window, request.Cursor, request.Limit)
		},
		Around:  boards.Around,
		Lookup:  boards.Lookup,
		Windows: boards.Windows,
	}
}
