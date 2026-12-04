// Package relationships coordinates social mutations and their optional effects.
package relationships

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type PublicAccount = relationships.PublicAccount
type FriendRequest = relationships.FriendRequest
type SocialRelationPage = relationships.SocialRelationPage
type FriendSuggestionPage = relationships.FriendSuggestionPage

type Effects struct {
	Notify  func(context.Context, *sql.Tx, string, string, string, any) error
	Removed func(context.Context, *sql.Tx, string, string, bool) error
}

type Social struct {
	db            *sql.DB
	effects       Effects
	canRemove     func(context.Context, *sql.Tx, string) error
	connectedOnly bool
}

func New(db *sql.DB, effects Effects) (*Social, error) {
	if db == nil {
		return nil, errors.New("social relationships require a database")
	}
	return &Social{db: db, effects: effects}, nil
}

// WithPlayerPolicy configures the player-facing adapter. Operator moderation
// and account cleanup use the base use cases with their own authorization.
func (s Social) WithPlayerPolicy(canRemove func(context.Context, *sql.Tx, string) error, connectedOnly bool) *Social {
	s.canRemove, s.connectedOnly = canRemove, connectedOnly
	return &s
}

func (s Social) notify(ctx context.Context, tx *sql.Tx, account, key, kind string, data any) error {
	if s.effects.Notify == nil {
		return nil
	}
	return s.effects.Notify(ctx, tx, account, key, kind, data)
}

func (s Social) changed(ctx context.Context, tx *sql.Tx, pair relationship, removed bool) error {
	if s.effects.Removed == nil {
		return nil
	}
	return s.effects.Removed(ctx, tx, pair.first, pair.second, removed)
}

func (s Social) SearchAccounts(ctx context.Context, viewer, name string) ([]PublicAccount, error) {
	accounts, err := relationships.SearchAccounts(ctx, s.db, viewer, name, s.connectedOnly)
	return accounts, DomainError(err)
}

func (s Social) Friends(ctx context.Context, viewer string) ([]PublicAccount, error) {
	return relationships.Friends(ctx, s.db, viewer, s.connectedOnly)
}

func (s Social) Blocks(ctx context.Context, viewer string) ([]PublicAccount, error) {
	return relationships.Blocks(ctx, s.db, viewer)
}

func (s Social) FriendRequests(ctx context.Context, account string) ([]FriendRequest, error) {
	return relationships.FriendRequests(ctx, s.db, account)
}

func (s Social) RequestFriend(ctx context.Context, sender, target string) error {
	return s.changeRelationship(ctx, sender, target, func(tx *sql.Tx, _ relationship) error {
		return s.requestFriend(ctx, tx, sender, target)
	})
}

func (s Social) requestFriend(ctx context.Context, tx *sql.Tx, sender, target string) error {
	id, err := relationships.Request(ctx, tx, sender, target)
	if err != nil || id == "" {
		return DomainError(err)
	}
	return s.notify(ctx, tx, target, "friend-request/"+id, "friend_request", map[string]string{"account_id": sender, "request_id": id})
}

func (s Social) AcceptFriend(ctx context.Context, recipient, sender string) error {
	return s.changeRelationship(ctx, sender, recipient, func(tx *sql.Tx, _ relationship) error {
		requestID, err := relationships.Accept(ctx, tx, sender, recipient)
		if err != nil || requestID == "" {
			return DomainError(err)
		}
		return s.notify(ctx, tx, sender, "friend-accepted/"+requestID, "friend_accepted", map[string]string{"account_id": recipient})
	})
}

func (s Social) RemoveFriend(ctx context.Context, account, other string, pendingOnly bool) error {
	return s.changeRelationship(ctx, account, other, func(tx *sql.Tx, pair relationship) error {
		if !pendingOnly && s.canRemove != nil {
			if err := s.canRemove(ctx, tx, account); err != nil {
				return err
			}
		}
		return s.removeFriendRelationship(ctx, tx, pair, pendingOnly)
	})
}

func (s Social) removeFriendRelationship(ctx context.Context, tx *sql.Tx, pair relationship, pendingOnly bool) error {
	removed, err := relationships.Remove(ctx, tx, pair.first, pair.second, pendingOnly)
	if err != nil || pendingOnly {
		return err
	}
	return s.changed(ctx, tx, pair, removed)
}

func (s Social) BlockAccount(ctx context.Context, account, target string) error {
	return s.changeRelationship(ctx, account, target, func(tx *sql.Tx, pair relationship) error {
		return s.blockAccount(ctx, tx, pair, account, target)
	})
}

func (s Social) blockAccount(ctx context.Context, tx *sql.Tx, pair relationship, account, target string) error {
	removed, err := relationships.Block(ctx, tx, account, target)
	if err != nil {
		return DomainError(err)
	}
	return s.changed(ctx, tx, pair, removed)
}

func (s Social) UnblockAccount(ctx context.Context, account, target string) error {
	return relationships.Unblock(ctx, s.db, account, target)
}

type relationship struct{ first, second string }

func orderedPair(left, right string) relationship {
	return relationship{min(left, right), max(left, right)}
}

func (s Social) changeRelationship(ctx context.Context, account, target string, change func(*sql.Tx, relationship) error) error {
	if account == target || !keys.Valid(target, 64) {
		return postgres.ErrInvalid
	}
	pair := orderedPair(account, target)
	_, err := postgres.InTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		if err := lockAccounts(ctx, tx, pair.first, pair.second); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, change(tx, pair)
	})
	return err
}

func DomainError(err error) error {
	switch err {
	case relationships.ErrInvalid:
		return postgres.ErrInvalid
	case relationships.ErrBlocked:
		return identity.ErrForbidden
	case relationships.ErrConflict:
		return postgres.ErrConflict
	case relationships.ErrNotFound:
		return postgres.ErrNotFound
	default:
		return err
	}
}
func (s Social) LookupPublicAccounts(ctx context.Context, viewer string, targets []string) ([]PublicAccount, error) {
	accounts, err := relationships.LookupPublicAccounts(ctx, s.db, viewer, targets, s.connectedOnly)
	return accounts, DomainError(err)
}

// RequestFriends sends invitations together. Accepting an incoming invitation
// remains an explicit operation.
func (s Social) RequestFriends(ctx context.Context, sender string, targets []string) error {
	return s.changeSocialBatch(ctx, sender, targets, nil, func(tx *sql.Tx, _ relationship, target string) error {
		return s.requestFriend(ctx, tx, sender, target)
	})
}

// RemoveFriends clears friendships or pending requests with the supplied accounts.
func (s Social) RemoveFriends(ctx context.Context, account string, targets []string) error {
	return s.changeSocialBatch(ctx, account, targets, s.canRemove, func(tx *sql.Tx, pair relationship, _ string) error {
		return s.removeFriendRelationship(ctx, tx, pair, false)
	})
}

// BlockAccounts adds blocks and clears the affected friendships and requests together.
func (s Social) BlockAccounts(ctx context.Context, account string, targets []string) error {
	return s.changeSocialBatch(ctx, account, targets, nil, func(tx *sql.Tx, pair relationship, target string) error {
		return s.blockAccount(ctx, tx, pair, account, target)
	})
}

func (s Social) changeSocialBatch(ctx context.Context, account string, targets []string, check func(context.Context, *sql.Tx, string) error,
	change func(*sql.Tx, relationship, string) error) error {
	if len(targets) == 0 || len(targets) > relationships.MaxBatchTargets {
		return postgres.ErrInvalid
	}
	for _, target := range targets {
		if !keys.Valid(target, 64) || target == account {
			return postgres.ErrInvalid
		}
	}
	targets = slices.Clone(targets)
	slices.Sort(targets)
	targets = slices.Compact(targets)
	lockOrder := slices.Concat(targets, []string{account})
	slices.Sort(lockOrder)
	_, err := postgres.InTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		// Acquire the same account lock order as individual relationship changes.
		if err := lockAccounts(ctx, tx, lockOrder...); err != nil {
			return struct{}{}, err
		}
		if check != nil {
			if err := check(ctx, tx, account); err != nil {
				return struct{}{}, err
			}
		}
		for _, target := range targets {
			if err := change(tx, orderedPair(account, target), target); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	return err
}

// SetFriendMetadata replaces the private JSON object the account owns on
// an accepted friendship. An empty object clears that side.
func (s Social) SetFriendMetadata(ctx context.Context, account, friend string, metadata json.RawMessage) error {
	if !keys.Valid(account, 64) {
		return postgres.ErrInvalid
	}
	value, err := relationships.ParseMetadata(metadata)
	if err != nil {
		return DomainError(err)
	}
	return s.changeRelationship(ctx, account, friend, func(tx *sql.Tx, _ relationship) error {
		return DomainError(relationships.SetMetadata(ctx, tx, account, friend, value))
	})
}

// WithAccounts serializes a caller's related writes with relationship changes.
func (s Social) WithAccounts(ctx context.Context, account, target string, work func(*sql.Tx) error) error {
	return s.changeRelationship(ctx, account, target, func(tx *sql.Tx, _ relationship) error { return work(tx) })
}

// RemoveFriendTx applies removal and its effects in an existing transaction.
// The caller has locked the two account rows.
func (s Social) RemoveFriendTx(ctx context.Context, tx *sql.Tx, left, right string) error {
	return s.removeFriendRelationship(ctx, tx, orderedPair(left, right), false)
}

func (s Social) SocialRelations(ctx context.Context, account, state, after string, limit int) (SocialRelationPage, error) {
	page, err := relationships.ListRelations(ctx, s.db, account, state, after, limit, true, s.connectedOnly)
	return page, DomainError(err)
}

func (s Social) FriendSuggestions(ctx context.Context, account, after string, limit int) (FriendSuggestionPage, error) {
	page, err := relationships.FriendSuggestions(ctx, s.db, account, after, limit)
	return page, DomainError(err)
}

func lockAccounts(ctx context.Context, tx *sql.Tx, ordered ...string) error {
	err := identity.LockAccounts(ctx, tx, ordered...)
	if postgres.IsMissing(err) {
		return postgres.ErrNotFound
	}
	return err
}
