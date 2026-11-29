package backend

import (
	"context"
	"database/sql"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
)

type SocialBatchInput struct {
	AccountIDs []string `json:"account_ids"`
}

func (a *API) registerSocialBatchRoutes() {
	a.Protect("POST /v1/social/accounts/lookup", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input SocialBatchInput
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		accounts, err := runGameREST(a, r, user, "social.accounts.lookup", input,
			func(ctx context.Context, projected SocialBatchInput) ([]PublicAccount, error) {
				return a.store.LookupPublicAccounts(ctx, user.ID, projected.AccountIDs)
			})
		return Respond(w, accounts, err)
	})
	a.Protect("POST /v1/social/friends/requests", a.socialBatchEndpoint("social.friends.request_batch", a.store.RequestFriends))
	a.Protect("DELETE /v1/social/friends", a.socialBatchEndpoint("social.friends.remove_batch", a.store.RemoveFriends))
	a.Protect("POST /v1/social/blocks", a.socialBatchEndpoint("social.blocks.add_batch", a.store.BlockAccounts))
}

func (s *Store) LookupPublicAccounts(ctx context.Context, viewer string, targets []string) ([]PublicAccount, error) {
	accounts, err := relationships.LookupPublicAccounts(ctx, s.db, viewer, targets)
	return accounts, relationshipError(err)
}

func (a *API) socialBatchEndpoint(id string, change func(context.Context, string, []string) error) accountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input SocialBatchInput
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, id, input,
			func(ctx context.Context, projected SocialBatchInput) error {
				return change(ctx, user.ID, projected.AccountIDs)
			}))
	}
}

// RequestFriends sends invitations together. Accepting an incoming invitation
// remains an explicit operation.
func (s *Store) RequestFriends(ctx context.Context, sender string, targets []string) error {
	return s.changeSocialBatch(ctx, sender, targets, func(tx *sql.Tx, _ relationship, target string) error {
		return requestFriend(ctx, tx, sender, target)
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
	if len(targets) == 0 || len(targets) > relationships.MaxBatchTargets {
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
