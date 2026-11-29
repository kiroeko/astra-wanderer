// Package identity owns authenticated account and session records.
package identity

import (
	"errors"
	"time"
)

var ErrForbidden = errors.New("permission denied")

type Role string

const (
	Player    Role = "player"
	Moderator Role = "moderator"
	Operator  Role = "operator"
	Admin     Role = "admin"
)

type Account struct {
	ID              string `json:"id"`
	Email           string `json:"email"`
	Username        string `json:"username,omitempty"`
	DisplayName     string `json:"display_name"`
	Role            Role   `json:"role"`
	Guest           bool   `json:"guest,omitempty"`
	ProfileRevision string `json:"profile_revision,omitempty"`
}

type Identity struct {
	Account
	SessionID string `json:"session_id"`
	Scope     string `json:"scope"`
}

type Session struct {
	Identity
	AccessToken    string    `json:"access_token"`
	RefreshToken   string    `json:"refresh_token"`
	AccessExpires  time.Time `json:"access_expires"`
	RefreshExpires time.Time `json:"refresh_expires"`
}

func (role Role) Level() int {
	switch role {
	case Moderator:
		return 1
	case Operator:
		return 2
	case Admin:
		return 3
	default:
		return 0
	}
}
