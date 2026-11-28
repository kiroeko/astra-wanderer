package backend

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
)

const maxSocialBatchTargets = 64

type socialBatchInput struct {
	AccountIDs []string `json:"account_ids"`
}

func (a *API) registerSocialBatchRoutes() {
	a.Protect("POST /v1/social/friends/requests", socialBatchEndpoint(a.store.RequestFriends))
	a.Protect("DELETE /v1/social/friends", socialBatchEndpoint(a.store.RemoveFriends))
	a.Protect("POST /v1/social/blocks", socialBatchEndpoint(a.store.BlockAccounts))
}

func socialBatchEndpoint(change func(context.Context, string, []string) error) accountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input socialBatchInput
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		return emptyResponse(w, change(r.Context(), user.ID, input.AccountIDs))
	}
}

// RequestFriends sends invitations together. Accepting an incoming invitation
// remains an explicit operation.
func (s *Store) RequestFriends(ctx context.Context, sender string, targets []string) error {
	return s.changeSocialBatch(ctx, sender, targets, func(tx *sql.Tx, pair relationship, target string) error {
		return requestFriend(ctx, tx, pair, sender, target)
	})
}

// RemoveFriends clears friendships or pending requests with the supplied accounts.
func (s *Store) RemoveFriends(ctx context.Context, account string, targets []string) error {
	return s.changeSocialBatch(ctx, account, targets, func(tx *sql.Tx, pair relationship, _ string) error {
		return removeFriendRelationship(ctx, tx, pair, false)
	})
}

// BlockAccounts adds blocks and clears the affected friendships and requests together.
func (s *Store) BlockAccounts(ctx context.Context, account string, targets []string) error {
	return s.changeSocialBatch(ctx, account, targets, func(tx *sql.Tx, pair relationship, target string) error {
		return blockAccount(ctx, tx, pair, account, target)
	})
}

func (s *Store) changeSocialBatch(ctx context.Context, account string, targets []string,
	change func(*sql.Tx, relationship, string) error) error {
	if len(targets) == 0 || len(targets) > maxSocialBatchTargets {
		return ErrInvalid
	}
	for _, target := range targets {
		if !ValidKey(target, 64) || target == account {
			return ErrInvalid
		}
	}
	targets = slices.Clone(targets)
	slices.Sort(targets)
	targets = slices.Compact(targets)
	lockOrder := slices.Concat(targets, []string{account})
	slices.Sort(lockOrder)
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		// Acquire the same account lock order as individual relationship changes.
		if err := lockAccounts(ctx, tx, lockOrder...); err != nil {
			return struct{}{}, err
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
