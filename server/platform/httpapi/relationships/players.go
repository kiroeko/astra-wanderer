// Package relationships mounts friend, block, and relationship APIs.
package relationships

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	relationshipapp "github.com/kiroeko/astra-wanderer/server/platform/application/relationships"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type PageHookInput = httpapi.PageInput
type EmptyOperationInput = httpapi.EmptyInput
type PublicAccount = relationships.PublicAccount
type FriendRequest = relationships.FriendRequest
type PublicCharacter = relationships.PublicCharacter
type SocialRelationPage = relationships.SocialRelationPage
type FriendSuggestionPage = relationships.FriendSuggestionPage

type SocialRelationHookInput struct {
	PageHookInput
	State string `json:"state"`
}

type SocialTargetHookInput struct {
	AccountID string `json:"account_id"`
}

type SocialSearchHookInput struct {
	Name string `json:"name"`
}

type FriendMetadataHookInput struct {
	SocialTargetHookInput
	Metadata json.RawMessage `json:"metadata"`
}

type SocialBatchInput struct {
	AccountIDs []string `json:"account_ids"`
}

type PlayerOperations struct {
	Lookup       httpapi.GameOperation[SocialBatchInput, []PublicAccount]
	Search       httpapi.GameOperation[SocialSearchHookInput, []PublicAccount]
	Friends      httpapi.GameOperation[EmptyOperationInput, []PublicAccount]
	Requests     httpapi.GameOperation[EmptyOperationInput, []FriendRequest]
	Blocks       httpapi.GameOperation[EmptyOperationInput, []PublicAccount]
	RequestBatch httpapi.GameChange[SocialBatchInput]
	RemoveBatch  httpapi.GameChange[SocialBatchInput]
	BlockBatch   httpapi.GameChange[SocialBatchInput]
	Relations    httpapi.GameOperation[SocialRelationHookInput, SocialRelationPage]
	Suggestions  httpapi.GameOperation[PageHookInput, FriendSuggestionPage]
	Request      httpapi.GameChange[SocialTargetHookInput]
	Accept       httpapi.GameChange[SocialTargetHookInput]
	Cancel       httpapi.GameChange[SocialTargetHookInput]
	Remove       httpapi.GameChange[SocialTargetHookInput]
	Block        httpapi.GameChange[SocialTargetHookInput]
	Unblock      httpapi.GameChange[SocialTargetHookInput]
	Metadata     httpapi.GameChange[FriendMetadataHookInput]
}

type endpoints struct {
	player        httpapi.Player
	store         *relationshipapp.Social
	ops           PlayerOperations
	allowBlocking bool
}

func RegisterPlayer(player httpapi.Player, store *relationshipapp.Social, ops PlayerOperations, allowBlocking bool) error {
	if player == nil || store == nil {
		return errors.New("relationships require player authentication and social use cases")
	}
	host := endpoints{player: player, store: store, ops: ops, allowBlocking: allowBlocking}
	host.registerSocialRoutes()
	return nil
}

// RegisterCharacterProfiles adds the RPG-specific projection of a friend's profiles.
func RegisterCharacterProfiles(player httpapi.Player, lookup func(context.Context, string, string) ([]PublicCharacter, error),
	run httpapi.GameOperation[SocialTargetHookInput, []PublicCharacter]) error {
	if player == nil || lookup == nil {
		return errors.New("friend character profiles require authentication and a character query")
	}
	player("GET /v1/social/friends/{account}/characters", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		target := SocialTargetHookInput{r.PathValue("account")}
		list, err := run.Invoke(r.Context(), user, target,
			func(ctx context.Context, projected SocialTargetHookInput) ([]PublicCharacter, error) {
				if projected != target {
					return nil, httpjson.ErrInvalid
				}
				return lookup(ctx, user.ID, target.AccountID)
			})
		return httpjson.OK(w, list, err)
	})
	return nil
}

func (a endpoints) registerSocialRoutes() {
	a.registerSocialDirectoryRoutes()
	a.registerSocialBatchRoutes()
	a.player("GET /v1/social/accounts", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		input := SocialSearchHookInput{r.URL.Query().Get("name")}
		accounts, err := a.ops.Search.Invoke(r.Context(), user, input,
			func(ctx context.Context, projected SocialSearchHookInput) ([]PublicAccount, error) {
				return a.store.SearchAccounts(ctx, user.ID, projected.Name)
			})
		return httpjson.OK(w, accounts, err)
	})
	a.player("GET /v1/social/friends", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		friends, err := a.ops.Friends.Invoke(r.Context(), user, EmptyOperationInput{},
			func(ctx context.Context, _ EmptyOperationInput) ([]PublicAccount, error) {
				return a.store.Friends(ctx, user.ID)
			})
		return httpjson.OK(w, friends, err)
	})
	a.player("GET /v1/social/friend-requests", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		requests, err := a.ops.Requests.Invoke(r.Context(), user, EmptyOperationInput{},
			func(ctx context.Context, _ EmptyOperationInput) ([]FriendRequest, error) {
				return a.store.FriendRequests(ctx, user.ID)
			})
		return httpjson.OK(w, requests, err)
	})
	a.player("POST /v1/social/friends/{account}/request", a.socialTargetREST(a.ops.Request, a.store.RequestFriend))
	a.player("POST /v1/social/friends/{account}/accept", a.socialTargetREST(a.ops.Accept, a.store.AcceptFriend))
	a.player("PUT /v1/social/friends/{account}/metadata", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input struct {
			Metadata json.RawMessage `json:"metadata"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		original := FriendMetadataHookInput{SocialTargetHookInput: SocialTargetHookInput{r.PathValue("account")}, Metadata: input.Metadata}
		return httpjson.NoContent(w, a.ops.Metadata.Invoke(r.Context(), user, original,
			func(ctx context.Context, projected FriendMetadataHookInput) error {
				if projected.AccountID != original.AccountID {
					return httpjson.ErrInvalid
				}
				return a.store.SetFriendMetadata(ctx, user.ID, original.AccountID, projected.Metadata)
			}))
	})
	a.player("DELETE /v1/social/friends/{account}/request", a.socialTargetREST(a.ops.Cancel,
		func(ctx context.Context, actor, target string) error {
			return a.store.RemoveFriend(ctx, actor, target, true)
		}))
	a.player("DELETE /v1/social/friends/{account}", a.socialTargetREST(a.ops.Remove,
		func(ctx context.Context, actor, target string) error {
			return a.store.RemoveFriend(ctx, actor, target, false)
		}))
	if a.allowBlocking {
		a.registerBlockingRoutes()
	}
}

func (a endpoints) registerBlockingRoutes() {
	a.player("GET /v1/social/blocks", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		blocks, err := a.ops.Blocks.Invoke(r.Context(), user, EmptyOperationInput{},
			func(ctx context.Context, _ EmptyOperationInput) ([]PublicAccount, error) {
				return a.store.Blocks(ctx, user.ID)
			})
		return httpjson.OK(w, blocks, err)
	})
	a.player("POST /v1/social/blocks/{account}", a.socialTargetREST(a.ops.Block, a.store.BlockAccount))
	a.player("DELETE /v1/social/blocks/{account}", a.socialTargetREST(a.ops.Unblock, a.store.UnblockAccount))
	a.player("POST /v1/social/blocks", a.socialBatchEndpoint(a.ops.BlockBatch, a.store.BlockAccounts))
}

func (a endpoints) registerSocialBatchRoutes() {
	a.player("POST /v1/social/accounts/lookup", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input SocialBatchInput
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		accounts, err := a.ops.Lookup.Invoke(r.Context(), user, input,
			func(ctx context.Context, projected SocialBatchInput) ([]PublicAccount, error) {
				return a.store.LookupPublicAccounts(ctx, user.ID, projected.AccountIDs)
			})
		return httpjson.OK(w, accounts, err)
	})
	a.player("POST /v1/social/friends/requests", a.socialBatchEndpoint(a.ops.RequestBatch, a.store.RequestFriends))
	a.player("DELETE /v1/social/friends", a.socialBatchEndpoint(a.ops.RemoveBatch, a.store.RemoveFriends))
}

func (a endpoints) socialBatchEndpoint(run httpapi.GameChange[SocialBatchInput], change func(context.Context, string, []string) error) httpapi.AccountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input SocialBatchInput
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		return httpjson.NoContent(w, run.Invoke(r.Context(), user, input,
			func(ctx context.Context, projected SocialBatchInput) error {
				return change(ctx, user.ID, projected.AccountIDs)
			}))
	}
}

func (a endpoints) registerSocialDirectoryRoutes() {
	a.player("GET /v1/social/relations", a.listSocialRelations)
	a.player("GET /v1/social/friends/suggestions", a.listFriendSuggestions)
}

func (a endpoints) listSocialRelations(w http.ResponseWriter, r *http.Request, viewer identity.Identity) error {
	query, limit, err := httpjson.KeysetPageQuery(r, "state")
	if err != nil {
		return err
	}
	input := SocialRelationHookInput{PageHookInput: PageHookInput{Cursor: query.Get("after"), Limit: limit}, State: query.Get("state")}
	page, err := a.ops.Relations.Invoke(r.Context(), viewer, input,
		func(ctx context.Context, projected SocialRelationHookInput) (SocialRelationPage, error) {
			if !a.allowBlocking && projected.State == "blocked" {
				return SocialRelationPage{}, httpjson.ErrInvalid
			}
			return a.store.SocialRelations(ctx, viewer.ID, projected.State, projected.Cursor, projected.Limit)
		})
	return httpjson.OK(w, page, err)
}

func (a endpoints) listFriendSuggestions(w http.ResponseWriter, r *http.Request, viewer identity.Identity) error {
	query, limit, err := httpjson.KeysetPageQuery(r)
	if err != nil {
		return err
	}
	input := PageHookInput{Cursor: query.Get("after"), Limit: limit}
	page, err := a.ops.Suggestions.Invoke(r.Context(), viewer, input,
		func(ctx context.Context, projected PageHookInput) (FriendSuggestionPage, error) {
			return a.store.FriendSuggestions(ctx, viewer.ID, projected.Cursor, projected.Limit)
		})
	return httpjson.OK(w, page, err)
}

func (a endpoints) socialTargetREST(run httpapi.GameChange[SocialTargetHookInput], execute func(context.Context, string, string) error) httpapi.AccountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		input := SocialTargetHookInput{AccountID: r.PathValue("account")}
		err := run.Invoke(r.Context(), user, input, func(ctx context.Context, projected SocialTargetHookInput) error {
			if projected != input {
				return httpjson.ErrInvalid
			}
			return execute(ctx, user.ID, input.AccountID)
		})
		return httpjson.NoContent(w, err)
	}
}
