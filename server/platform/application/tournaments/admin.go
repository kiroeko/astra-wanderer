package tournaments

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type Administration struct {
	Reads tournaments.Repository
	db    *sql.DB
}

func NewAdministration(db *sql.DB) (*Administration, error) {
	if db == nil {
		return nil, errors.New("tournament administration requires PostgreSQL")
	}
	return &Administration{db: db, Reads: tournaments.New(db)}, nil
}

func (s *Administration) Create(ctx context.Context, operator string, input tournaments.Schedule) (tournaments.Instance, error) {
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (tournaments.Instance, error) {
		event, err := tournaments.CreateTx(ctx, tx, input)
		if err != nil {
			return tournaments.Instance{}, err
		}
		return event, staff.WriteCompletedAuditTx(ctx, tx, operator, "create_tournament", event.ID, map[string]string{
			"mode": event.Mode, "name": event.Name,
		})
	})
}

func (s *Administration) CreateSeries(ctx context.Context, operator string, input tournaments.SeriesDefinition) (tournaments.Series, error) {
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (tournaments.Series, error) {
		series, created, err := tournaments.CreateSeriesTx(ctx, tx, input)
		if err != nil || !created {
			return series, err
		}
		return series, staff.WriteCompletedAuditTx(ctx, tx, operator, "create_tournament_series", series.ID, map[string]string{
			"key": series.Key, "mode": series.Mode,
		})
	})
}

const CancelAction = "cancel_tournament"

// CancelTrusted stops an unsettled instance. Repeating a trusted command
// returns the recorded cancellation and writes no second audit event.
func (s *Administration) CancelTrusted(ctx context.Context, tournament, reason string) (tournaments.Cancellation, error) {
	reason = strings.TrimSpace(reason)
	if !keys.Valid(tournament, 64) || !staff.ValidReason(reason) {
		return tournaments.Cancellation{}, tournaments.ErrInvalid
	}
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (tournaments.Cancellation, error) {
		receipt, changed, err := tournaments.CancelTx(ctx, tx, tournament)
		if err != nil || !changed {
			return receipt, err
		}
		return receipt, staff.WriteCompletedAuditTx(ctx, tx, "runtime", CancelAction, tournament, struct {
			Reason string `json:"reason"`
		}{reason})
	})
}

type RankChange struct {
	Revision   string `json:"revision"`
	Reason     string `json:"reason"`
	Historical bool   `json:"historical,omitempty"`
}

func (s *Administration) ChangeRank(ctx context.Context, actor identity.Identity, requestKey, tournament, character string,
	input RankChange, correction *tournaments.RankCorrection) error {
	revision, err := strconv.ParseInt(input.Revision, 10, 64)
	if !keys.Valid(tournament, 64) || !keys.Valid(character, 64) || err != nil || revision < 1 || input.Revision != strconv.FormatInt(revision, 10) {
		return tournaments.ErrInvalid
	}
	action, permission := "disqualify_tournament_entry", "rankings.delete"
	if correction != nil {
		action, permission = "correct_tournament_rank", "rankings.write"
	}
	if input.Historical {
		action = "hide_historical_tournament_entry"
		if correction != nil {
			action = "correct_historical_tournament_rank"
		}
	}
	auditInput := struct {
		Character string `json:"character_id"`
		Revision  string `json:"revision"`
		*tournaments.RankCorrection
	}{Character: character, Revision: input.Revision, RankCorrection: correction}
	_, err = staff.RecordChange(ctx, s.db, actor, permission, requestKey, action, tournament, input.Reason, auditInput, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, tournaments.UpdateRankTx(ctx, tx, tournament, character, revision, correction, input.Historical)
	})
	return err
}

func (s *Administration) Cancel(ctx context.Context, actor identity.Identity, request, tournament, reason string) (tournaments.Cancellation, error) {
	if !keys.Valid(tournament, 64) {
		return tournaments.Cancellation{}, tournaments.ErrInvalid
	}
	const permission = "tournaments.write"
	return staff.RecordChange(ctx, s.db, actor, permission, request,
		CancelAction, tournament, reason, nil, func(tx *sql.Tx) (tournaments.Cancellation, error) {
			receipt, changed, err := tournaments.CancelTx(ctx, tx, tournament)
			if err == nil && !changed {
				return tournaments.Cancellation{}, tournaments.ErrCanceled
			}
			return receipt, err
		})
}

type GrantAttemptsInput struct {
	Character string `json:"character_id"`
	Request   string `json:"request_id"`
	Amount    uint32 `json:"amount"`
}

func (s *Administration) GrantAttempts(ctx context.Context, operator, tournament string, input GrantAttemptsInput) (tournaments.Allowance, error) {
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (tournaments.Allowance, error) {
		grant, fresh, err := tournaments.GrantAttemptsTx(ctx, tx, tournament, input.Character, input.Request, input.Amount)
		if err != nil || !fresh {
			return grant, err
		}
		return grant, staff.WriteCompletedAuditTx(ctx, tx, operator, "grant_tournament_attempts", tournament, input)
	})
}
