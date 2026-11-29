package postgres

import (
	"database/sql"
	"errors"
)

var (
	ErrInvalid  = errors.New("invalid request")
	ErrNotFound = errors.New("record not found")
	ErrConflict = errors.New("record already exists or has changed")
	ErrLimit    = errors.New("request limit reached")
)

func SQLState(err error) string {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState()
	}
	return ""
}

func IsMissing(err error) bool { return errors.Is(err, sql.ErrNoRows) }

func DuplicateRecord(err error) error {
	if SQLState(err) == "23505" {
		return ErrConflict
	}
	return err
}

// ChangedRevision verifies that a compare-and-set write matched its row.
func ChangedRevision(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrConflict
	}
	return nil
}
