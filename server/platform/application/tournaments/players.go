package tournaments

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

type Players struct {
	Reads tournaments.Repository
	owns  func(ctx context.Context, account, participant string) error
}

func NewPlayers(db *sql.DB, owns func(ctx context.Context, account, participant string) error) (*Players, error) {
	if db == nil || owns == nil {
		return nil, errors.New("tournament entry requires PostgreSQL and participant ownership")
	}
	return &Players{Reads: tournaments.New(db), owns: owns}, nil
}

func (s *Players) Enter(ctx context.Context, tournament, account, character string) error {
	if !keys.Valid(tournament, 64) || !keys.Valid(character, 64) {
		return tournaments.ErrInvalid
	}
	if err := s.owns(ctx, account, character); err != nil {
		return err
	}
	return s.Reads.Enter(ctx, tournament, character)
}

func (s *Players) Entry(ctx context.Context, tournament, account, character string) (tournaments.Entry, error) {
	if !keys.Valid(tournament, 64) || !keys.Valid(character, 64) {
		return tournaments.Entry{}, tournaments.ErrInvalid
	}
	if err := s.owns(ctx, account, character); err != nil {
		return tournaments.Entry{}, err
	}
	return s.Reads.Entry(ctx, tournament, character)
}
