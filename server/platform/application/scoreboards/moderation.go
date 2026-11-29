package scoreboards

import (
	"context"
	"database/sql"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type Moderation struct {
	db     *sql.DB
	boards scoreboards.Repository
}

func NewModeration(db *sql.DB) Moderation {
	return Moderation{db: db, boards: scoreboards.New(db)}
}

type EntryChange struct {
	ParticipantID string `json:"participant_id"`
	WindowID      uint64 `json:"window_id"`
	Revision      string `json:"revision"`
	Historical    bool   `json:"historical,omitempty"`
	Score         *int64 `json:"score,omitempty"`
	Secondary     *int64 `json:"secondary_score,omitempty"`
}

func (m Moderation) Directory(ctx context.Context, after string, limit int) (scoreboards.Directory, error) {
	return m.boards.List(ctx, after, limit)
}

func (m Moderation) Entries(ctx context.Context, board, participant string, window *uint64, after string, limit int) (scoreboards.Page, error) {
	if limit < 1 || limit > 100 || participant != "" && after != "" {
		return scoreboards.Page{}, scoreboards.ErrInvalid
	}
	if participant != "" {
		return m.boards.ParticipantEntry(ctx, board, participant, window)
	}
	return m.boards.Entries(ctx, board, window, after, limit)
}

func (m Moderation) Windows(ctx context.Context, board string, before uint64, limit int) (scoreboards.WindowsPage, error) {
	return m.boards.Windows(ctx, board, before, limit)
}

func (m Moderation) Create(ctx context.Context, actor identity.Identity, key, reason string, input scoreboards.Definition) (scoreboards.Board, error) {
	definition, err := scoreboards.NormalizeDefinition(input)
	if err != nil {
		return scoreboards.Board{}, err
	}
	return staff.RecordChange(ctx, m.db, actor, "rankings.write", key, "create_scoreboard", definition.Key, reason, definition,
		func(tx *sql.Tx) (scoreboards.Board, error) { return scoreboards.CreateUniqueTx(ctx, tx, definition) })
}

func (m Moderation) Delete(ctx context.Context, actor identity.Identity, key, reason, boardID string) error {
	if !scoreboards.ValidID(boardID) {
		return scoreboards.ErrInvalid
	}
	_, err := staff.RecordChange(ctx, m.db, actor, "rankings.delete", key, "delete_scoreboard", boardID, reason, struct{}{},
		func(tx *sql.Tx) (struct{}, error) { return struct{}{}, scoreboards.DeleteRequiredTx(ctx, tx, boardID) })
	return err
}

func (m Moderation) ReviseEntry(ctx context.Context, actor identity.Identity, key, reason, boardID string, change EntryChange) error {
	revision, err := strconv.ParseInt(change.Revision, 10, 64)
	if !scoreboards.ValidID(boardID) || !keys.Valid(change.ParticipantID, 64) || err != nil ||
		revision < 1 || strconv.FormatInt(revision, 10) != change.Revision {
		return scoreboards.ErrInvalid
	}
	permission, action := "rankings.delete", "delete_scoreboard_entry"
	if change.Historical {
		action = "hide_historical_scoreboard_entry"
	}
	var value *scoring.Value
	if change.Score != nil || change.Secondary != nil {
		if change.Score == nil || change.Secondary == nil || !scoring.Valid(*change.Score) || !scoring.Valid(*change.Secondary) {
			return scoreboards.ErrInvalid
		}
		value = &scoring.Value{Score: *change.Score, Secondary: *change.Secondary}
		permission, action = "rankings.write", "correct_scoreboard_entry"
		if change.Historical {
			action = "correct_historical_scoreboard_entry"
		}
	}
	_, err = staff.RecordChange(ctx, m.db, actor, permission, key, action, boardID, reason, change, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, scoreboards.ReviseEntryTx(ctx, tx, boardID, scoreboards.EntryRevision{
			ParticipantID: change.ParticipantID, WindowID: change.WindowID, Revision: revision, Historical: change.Historical, Score: value,
		})
	})
	return err
}
