package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func TestPostgresRESTGuildHooksAcrossHosts(t *testing.T) {
	primary, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	owner := roomTestSession(t, ctx, primary, Player, "game")
	visitor := roomTestSession(t, ctx, peer, Player, "game")
	member := roomTestSession(t, ctx, primary, Player, "game")
	label := "Guild " + rand.Text()[:8]
	var edited, reviewed atomic.Int64
	configure := func(options *APIOptions) {
		options.OperationHooks = []OperationHook{
			NewOperationHook[GuildProfileHookInput, guilds.Guild]("guilds.update",
				func(_ context.Context, _ OperationCaller, input *GuildProfileHookInput) error {
					description := "policy description"
					input.Description = &description
					return nil
				},
				func(ctx context.Context, caller OperationCaller, input GuildProfileHookInput, result guilds.Guild) error {
					saved, err := primary.Guilds.Current(ctx, caller.ActorAccountID)
					if err != nil || saved == nil || saved.ID != input.GuildID || saved.Description != result.Description ||
						saved.Revision != result.Revision {
						return errors.New("guild profile was not committed")
					}
					edited.Add(1)
					return ErrForbidden
				}),
			NewOperationHook[GuildApplicationReviewHookInput, EmptyOperationInput]("guilds.applications.review",
				func(_ context.Context, _ OperationCaller, input *GuildApplicationReviewHookInput) error {
					input.Decision = "approve"
					return nil
				},
				func(_ context.Context, _ OperationCaller, _ GuildApplicationReviewHookInput, _ EmptyOperationInput) error {
					reviewed.Add(1)
					return nil
				}),
			NewOperationHook[GuildRoleHookInput, EmptyOperationInput]("guilds.change_member_role",
				func(_ context.Context, _ OperationCaller, input *GuildRoleHookInput) error {
					input.AccountID = owner.ID
					return nil
				}, nil),
		}
	}
	a, b := guestTestHost(t, primary, configure), guestTestHost(t, peer, configure)
	var guild guilds.Guild
	roomTestRequest(t, ctx, a, http.MethodPost, "/v1/guilds", owner.AccessToken, fmt.Sprintf(`{"name":%q}`, label), 200, &guild)
	path := "/v1/guilds/" + guild.ID
	editBody := fmt.Sprintf(`{"revision":%q,"description":"original description"}`, guild.Revision)
	roomTestRequest(t, ctx, a, http.MethodPatch, path, visitor.AccessToken, editBody, 403, nil)
	var updated guilds.Guild
	roomTestRequest(t, ctx, b, http.MethodPatch, path, owner.AccessToken, editBody, 200, &updated)
	roomTestRequest(t, ctx, a, http.MethodPatch, path, owner.AccessToken, editBody, 409, nil)
	if updated.Description != "policy description" || updated.Revision == guild.Revision || edited.Load() != 1 {
		t.Fatalf("incorrect profile response or observation: %+v, %d", updated, edited.Load())
	}
	var application guilds.Application
	roomTestRequest(t, ctx, a, http.MethodPost, path+"/applications", member.AccessToken, "", 200, &application)
	reviewPath := path + "/applications/" + application.ID
	roomTestRequest(t, ctx, b, http.MethodPatch, reviewPath, visitor.AccessToken, `{"decision":"reject"}`, 403, nil)
	roomTestRequest(t, ctx, b, http.MethodPatch, reviewPath, owner.AccessToken, `{"decision":"reject"}`, 204, nil)
	roomTestRequest(t, ctx, a, http.MethodPatch, path+"/members/"+member.ID, owner.AccessToken, `{"role":"officer"}`, 400, nil)
	var current struct {
		Guild *guilds.Guild `json:"guild"`
	}
	roomTestRequest(t, ctx, a, http.MethodGet, "/v1/guilds/current", member.AccessToken, "", 200, &current)
	if current.Guild == nil || current.Guild.ID != guild.ID || current.Guild.Size != 2 || reviewed.Load() != 1 {
		t.Fatalf("wrong membership or review observation after retry: %+v, %d", current.Guild, reviewed.Load())
	}
}

func TestPostgresRESTStorageIndexHookAcrossHosts(t *testing.T) {
	primary, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	owner := roomTestSession(t, ctx, primary, Player, "game")
	viewer := roomTestSession(t, ctx, peer, Player, "game")
	collection := StorageCollection{Key: "hook-index-" + rand.Text()[:8], PublicRead: true,
		Indexes: []StorageIndex{{Name: "tag", Path: "tag", Kind: "string"}, {Name: "alternate", Path: "tag", Kind: "string"}}}
	var queried atomic.Int64
	configure := func(options *APIOptions) {
		options.Collections = append(options.Collections, collection)
		options.OperationHooks = []OperationHook{
			NewOperationHook[StorageIndexHookInput, StorageIndexHookResults]("storage.query",
				func(_ context.Context, _ OperationCaller, input *StorageIndexHookInput) error {
					switch input.Query.Limit {
					case 3:
						input.Owner = owner.ID
					case 4:
						input.Query.Limit = 65
					case 5:
						input.Query.Any[0].Index = "alternate"
					default:
						if len(input.Query.All) != 0 {
							input.Query.All[0].Value = json.RawMessage(`"rewritten"`)
						} else {
							input.Query.Value = json.RawMessage(`"rewritten"`)
						}
					}
					return nil
				},
				func(_ context.Context, _ OperationCaller, _ StorageIndexHookInput, result StorageIndexHookResults) error {
					queried.Add(1)
					result.Objects[0].Value = json.RawMessage(`{"changed_by_after":true}`)
					return nil
				}),
		}
	}
	a, b := guestTestHost(t, primary, configure), guestTestHost(t, peer, configure)
	policy := StoragePolicy{Read: StorageReadOwner}
	_, err := primary.PutStorageObjects(ctx, []StorageWriteRequest{
		{Collection: collection, Owner: owner.ID, Key: "visible", Value: json.RawMessage(`{"tag":"rewritten"}`)},
		{Collection: collection, Owner: owner.ID, Key: "private", Value: json.RawMessage(`{"tag":"rewritten"}`), Policy: &policy},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/storage/" + collection.Key + "/query?owner_id=*"
	roomTestRequest(t, ctx, a, http.MethodPost, path, viewer.AccessToken, `{"index":"tag","limit":3}`, 400, nil)
	roomTestRequest(t, ctx, b, http.MethodPost, path, viewer.AccessToken, `{"index":"tag","limit":4}`, 400, nil)
	roomTestRequest(t, ctx, a, http.MethodPost, path, viewer.AccessToken, `{"any":[{"index":"tag","value":"original"}],"limit":5}`, 400, nil)
	var results StorageIndexHookResults
	roomTestRequest(t, ctx, b, http.MethodPost, path, viewer.AccessToken, `{"index":"tag","value":"original"}`, 200, &results)
	roomTestRequest(t, ctx, a, http.MethodPost, path, viewer.AccessToken,
		`{"all":[{"index":"tag","value":"original"}],"order":[{"index":"alternate"}]}`, 200, &results)
	if queried.Load() != 2 || len(results.Objects) != 1 || results.Objects[0].Key != "visible" ||
		string(results.Objects[0].Value) != `{"tag":"rewritten"}` {
		t.Fatalf("index hook bypassed policy or altered the real response: %+v", results)
	}
}
