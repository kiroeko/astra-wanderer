package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresRESTAuthenticationAndProfileHooks(t *testing.T) {
	primary, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	var rejectLogin atomic.Bool
	var logins, refreshes, updates atomic.Int64
	var afterLogin, afterRefresh OperationCaller
	observed := make(chan error, 1)
	configure := func(options *APIOptions) {
		options.OperationHooks = []OperationHook{
			NewOperationHook[EmptyOperationInput, SessionHookView]("sessions.login",
				func(_ context.Context, caller OperationCaller, _ *EmptyOperationInput) error {
					if caller != (OperationCaller{}) {
						return errors.New("unauthenticated login had an assigned caller")
					}
					if rejectLogin.Load() {
						return ErrForbidden
					}
					return nil
				},
				func(_ context.Context, caller OperationCaller, _ EmptyOperationInput, view SessionHookView) error {
					afterLogin = caller
					logins.Add(1)
					if view.AccessExpires.IsZero() || !view.RefreshExpires.After(view.AccessExpires) {
						return errors.New("invalid session observation")
					}
					panic("isolated observer")
				}),
			NewOperationHook[EmptyOperationInput, SessionHookView]("sessions.refresh",
				func(_ context.Context, caller OperationCaller, _ *EmptyOperationInput) error {
					if caller.ActorAccountID == "" || caller.SessionID == "" || caller.Operator {
						return ErrForbidden
					}
					return nil
				},
				func(_ context.Context, caller OperationCaller, _ EmptyOperationInput, _ SessionHookView) error {
					afterRefresh = caller
					refreshes.Add(1)
					return nil
				}),
			NewOperationHook[DisplayNameHookInput, AccountHookView]("accounts.update",
				func(ctx context.Context, _ OperationCaller, input *DisplayNameHookInput) error {
					switch input.DisplayName {
					case "reject":
						return ErrForbidden
					case "overflow":
						input.DisplayName = strings.Repeat("x", 40)
					case "wait":
						<-ctx.Done()
						return ctx.Err()
					default:
						input.DisplayName = "Checked " + input.DisplayName
					}
					return nil
				},
				func(ctx context.Context, caller OperationCaller, input DisplayNameHookInput, result AccountHookView) error {
					updates.Add(1)
					var saved string
					err := primary.db.QueryRowContext(ctx, "SELECT display_name FROM accounts WHERE id = $1", caller.ActorAccountID).Scan(&saved)
					if err == nil && (saved != input.DisplayName || saved != result.DisplayName || caller.SubjectAccountID != result.ID) {
						err = errors.New("after hook did not observe committed profile")
					}
					observed <- err
					return errors.New("observer failure must preserve the profile response")
				}),
		}
	}
	a, b := guestTestHost(t, primary, configure), guestTestHost(t, peer, configure)
	b.Config.Handler.(*API).operations["accounts.update"].definition.Timeout = 55 * time.Millisecond
	username, password := strings.ToLower(rand.Text()), rand.Text()
	account, err := primary.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Initial", Password: password}, Player)
	if err != nil {
		t.Fatal(err)
	}
	loginBody := fmt.Sprintf(`{"username":%q,"password":%q}`, username, password)
	rejectLogin.Store(true)
	roomTestRequest(t, ctx, a, http.MethodPost, "/v1/sessions", "", loginBody, 403, nil)
	rejectLogin.Store(false)
	roomTestRequest(t, ctx, b, http.MethodPost, "/v1/sessions", "", fmt.Sprintf(`{"username":%q,"password":"wrong password"}`, username), 401, nil)
	var session Session
	roomTestRequest(t, ctx, b, http.MethodPost, "/v1/sessions", "", loginBody, 201, &session)
	if logins.Load() != 1 || session.AccessToken == "" || session.RefreshToken == "" || afterLogin.ActorAccountID != account.ID ||
		afterLogin.SubjectAccountID != account.ID || afterLogin.SessionID != session.SessionID {
		t.Fatalf("session was not signed independently of the hook: before view %+v", afterLogin)
	}
	refreshBody := fmt.Sprintf(`{"refresh_token":%q}`, session.RefreshToken)
	var refreshed Session
	roomTestRequest(t, ctx, a, http.MethodPost, "/v1/sessions/refresh", "", refreshBody, 200, &refreshed)
	roomTestRequest(t, ctx, b, http.MethodPost, "/v1/sessions/refresh", "", refreshBody, 401, nil)
	operator := roomTestSession(t, ctx, primary, Admin, "operator")
	roomTestRequest(t, ctx, a, http.MethodPost, "/v1/sessions/refresh", "", fmt.Sprintf(`{"refresh_token":%q}`, operator.RefreshToken), 200, nil)
	if refreshes.Load() != 1 || afterRefresh.SessionID != session.SessionID || refreshed.AccessToken == session.AccessToken ||
		refreshed.RefreshToken == session.RefreshToken {
		t.Fatalf("unsafe refresh hook or credential outcome: %+v", afterRefresh)
	}
	var before Identity
	roomTestRequest(t, ctx, a, http.MethodGet, "/v1/accounts/me", refreshed.AccessToken, "", 200, &before)
	patch := func(name, revision string, status int, response *Identity) {
		t.Helper()
		body := fmt.Sprintf(`{"display_name":%q,"revision":%q}`, name, revision)
		var output any
		if response != nil {
			output = response
		}
		roomTestRequest(t, ctx, b, http.MethodPatch, "/v1/accounts/me", refreshed.AccessToken, body, status, output)
	}
	patch("reject", before.ProfileRevision, 403, nil)
	patch("overflow", before.ProfileRevision, 400, nil)
	patch("wait", before.ProfileRevision, 503, nil)
	if updates.Load() != 0 {
		t.Fatal("failed changes invoked an after hook")
	}
	var updated Identity
	patch("Name", before.ProfileRevision, 200, &updated)
	if err := <-observed; err != nil || updated.DisplayName != "Checked Name" || updated.Username != username || updated.ProfileRevision == before.ProfileRevision {
		t.Fatalf("incorrect committed profile: %+v %v", updated, err)
	}
	patch("Old revision", before.ProfileRevision, 409, nil)
	if updates.Load() != 1 {
		t.Fatal("stale profile revision invoked an after hook")
	}
	roomTestRequest(t, ctx, a, http.MethodDelete, "/v1/sessions/current", refreshed.AccessToken, "", 204, nil)
	roomTestRequest(t, ctx, b, http.MethodGet, "/v1/accounts/me", refreshed.AccessToken, "", 401, nil)
}

func TestPostgresRESTStorageSocialAndRankingHooks(t *testing.T) {
	primary, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	viewer := roomTestSession(t, ctx, primary, Player, "game")
	other := roomTestSession(t, ctx, primary, Player, "game")
	var writes, looks, ranks atomic.Int64
	configure := func(options *APIOptions) {
		options.OperationHooks = []OperationHook{
			NewOperationHook[StorageBatch[StorageWriteHookInput], StorageBatch[StorageObject]]("storage.batch_write",
				func(_ context.Context, caller OperationCaller, input *StorageBatch[StorageWriteHookInput]) error {
					for i := range input.Objects {
						object := &input.Objects[i]
						switch object.Key {
						case "redirect":
							object.Owner = caller.ActorAccountID
						case "invalid":
							object.Value = json.RawMessage(`["not an object"]`)
						default:
							object.Value = json.RawMessage(`{"rewritten":9007199254740993}`)
						}
					}
					return nil
				},
				func(_ context.Context, _ OperationCaller, _ StorageBatch[StorageWriteHookInput], result StorageBatch[StorageObject]) error {
					writes.Add(1)
					result.Objects[0].Value = json.RawMessage(`{"mutated_by_after":true}`)
					return ErrForbidden
				}),
			NewOperationHook[SocialBatchInput, []PublicAccount]("social.accounts.lookup",
				func(_ context.Context, _ OperationCaller, input *SocialBatchInput) error {
					input.AccountIDs = []string{other.ID}
					return nil
				},
				func(_ context.Context, _ OperationCaller, _ SocialBatchInput, _ []PublicAccount) error {
					looks.Add(1)
					return nil
				}),
			NewOperationHook[PageHookInput, scoreboards.Directory]("scoreboards.directory", func(_ context.Context, _ OperationCaller, input *PageHookInput) error {
				if input.Limit == 77 {
					input.Limit = 1001
				} else {
					input.Limit = 1
				}
				return nil
			}, func(_ context.Context, _ OperationCaller, _ PageHookInput, _ scoreboards.Directory) error {
				ranks.Add(1)
				return nil
			}),
		}
	}
	a, b := guestTestHost(t, primary, configure), guestTestHost(t, peer, configure)
	const collection = "guest-fixture-saves"
	const write = "/v1/storage/batch/write"
	batch := func(key, otherTarget string) string {
		return fmt.Sprintf(`{"objects":[{"collection":%q,"key":"safe","value":{"original":true}},{"collection":%q,"key":%q,"owner_id":%q,"value":{"original":true}}]}`,
			collection, collection, key, otherTarget)
	}
	roomTestRequest(t, ctx, a, http.MethodPost, write, viewer.AccessToken, batch("redirect", other.ID), 400, nil)
	roomTestRequest(t, ctx, a, http.MethodPost, write, viewer.AccessToken, batch("unauthorized", other.ID), 403, nil)
	roomTestRequest(t, ctx, b, http.MethodPost, write, viewer.AccessToken, batch("invalid", ""), 400, nil)
	roomTestRequest(t, ctx, a, http.MethodGet, "/v1/storage/"+collection+"/safe", viewer.AccessToken, "", 404, nil)
	var stored StorageBatch[StorageObject]
	roomTestRequest(t, ctx, b, http.MethodPost, write, viewer.AccessToken, batch("also-safe", ""), 200, &stored)
	var thirdHost StorageObject
	roomTestRequest(t, ctx, a, http.MethodGet, "/v1/storage/"+collection+"/safe", viewer.AccessToken, "", 200, &thirdHost)
	if len(stored.Objects) != 2 || !strings.Contains(string(thirdHost.Value), "9007199254740993") ||
		string(stored.Objects[0].Value) != string(thirdHost.Value) || writes.Load() != 1 {
		t.Fatalf("hook write/reread did not yield the same persisted data: %+v %+v", stored, thirdHost)
	}
	profilePath := "/v1/social/accounts/lookup"
	var found []PublicAccount
	lookup := fmt.Sprintf(`{"account_ids":[%q]}`, viewer.ID)
	roomTestRequest(t, ctx, b, http.MethodPost, profilePath, "", lookup, 401, nil)
	roomTestRequest(t, ctx, b, http.MethodPost, profilePath, viewer.AccessToken, lookup, 200, &found)
	if len(found) != 1 || found[0].ID != other.ID {
		t.Fatalf("lookup hook did not apply: %+v", found)
	}
	if err := primary.BlockAccount(ctx, other.ID, viewer.ID); err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, a, http.MethodPost, profilePath, viewer.AccessToken, lookup, 200, &found)
	if len(found) != 0 || looks.Load() != 2 {
		t.Fatalf("lookup hook bypassed public visibility or observed unauthenticated input: %+v", found)
	}
	for range 2 {
		if _, err := primary.Scoreboards.Create(ctx, scoreboards.Definition{Key: "hooks-" + rand.Text(), Name: "Hook", Order: scoring.Descending, Rule: scoring.Replace}); err != nil {
			t.Fatal(err)
		}
	}
	const directory = "/v1/scoreboards?limit="
	roomTestRequest(t, ctx, a, http.MethodGet, directory+"77", viewer.AccessToken, "", 400, nil)
	var page scoreboards.Directory
	roomTestRequest(t, ctx, b, http.MethodGet, directory+"20", viewer.AccessToken, "", 200, &page)
	if len(page.Boards) != 1 || ranks.Load() != 1 {
		t.Fatalf("rank family hooks failed revalidation or pagination: %+v", page)
	}
}
