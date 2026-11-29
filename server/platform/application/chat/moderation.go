// Package chat coordinates operator chat history and moderation transactions.
package chat

import (
	"database/sql"
	"errors"
)

type Moderation struct{ db *sql.DB }

func NewModeration(db *sql.DB) (*Moderation, error) {
	if db == nil {
		return nil, errors.New("chat moderation requires a database")
	}
	return &Moderation{db: db}, nil
}
