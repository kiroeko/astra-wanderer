package backend

import (
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/seasons"
)

func seasonServiceError(err error) error {
	switch {
	case errors.Is(err, seasons.ErrInvalid):
		return ErrInvalid
	case errors.Is(err, seasons.ErrOverlap):
		return ErrConflict
	default:
		return err
	}
}

func scoreServiceError(err error) error {
	switch {
	case errors.Is(err, scoring.ErrInvalid):
		return ErrInvalid
	case errors.Is(err, scoring.ErrOverflow):
		return ErrConflict
	default:
		return err
	}
}
