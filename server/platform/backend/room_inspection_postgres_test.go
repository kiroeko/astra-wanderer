package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type roomInspectionWorld struct{ idleWorld }

func (roomInspectionWorld) InitialFrame() (netcode.Frame, error) {
	return inspectionTestFrame(0), nil
}

func (roomInspectionWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	return inspectionTestFrame(input.Tick), nil
}

func inspectionTestFrame(tick netcode.Tick) netcode.Frame {
	return netcode.Frame{
		Actors: []netcode.ActorState{{ID: 1 << 31, Data: []byte("private-actor-data")}},
		Records: []netcode.RoomRecord{
			{Collection: "test", ID: "public", Data: fmt.Appendf(nil, "%d", tick)},
			{Collection: "test", ID: "private", Owner: 1 << 31, Data: []byte("owner-only")},
		},
	}
}

func TestPostgresRoomInspectionAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var projections atomic.Int32
	var pluginInstances atomic.Uint32
	var validations atomic.Int32
	mode := Mode{Key: "inspectable", Options: netcode.RoomOptions{
		Config:   netcode.DefaultRoomConfig(),
		NewWorld: func([]byte) (netcode.World, error) { return roomInspectionWorld{}, nil },
		Actions:  []netcode.ActionRegistration{{Kind: 7, Name: "readiness", PayloadBytes: []int{4, 0}}},
		Plugins: []*netcode.RoomPlugin{{Name: "instance-commands", New: func(netcode.RoomPluginContext) (netcode.RoomPluginHooks, error) {
			return netcode.RoomPluginHooks{Actions: []netcode.ActionRegistration{{
				Kind: 40 + pluginInstances.Add(1),
				Validate: func(netcode.RoomMember, []byte) bool {
					validations.Add(1)
					return true
				},
			}}}, nil
		}}},
		InspectState: func(source netcode.RoomInspectionSource) (map[string]any, error) {
			projections.Add(1)
			sample, _ := source.PublicRecord("test", "public")
			private, visible := source.PublicRecord("test", "private")
			return map[string]any{"sample": string(sample), "detail": map[string]any{"payload": strings.Repeat("x", 1025)},
				"visible": visible, "private": string(private)}, nil
		},
	}}
	first, second, entry, worker := roomTestHostsWithWorker(t, ctx, store, mode)
	owner := roomTestSession(t, ctx, store, Player, "game")
	inspector := roomTestSession(t, ctx, store, Operator, "operator")
	moderator := roomTestSession(t, ctx, store, Moderator, "operator")
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	create := func(host *Rooms, mode string) string {
		t.Helper()
		view, err := host.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Shared visible name", Mode: mode, Unlisted: true}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return "/v1/admin/rooms/" + view.ID + "/inspect"
	}
	remotePath := create(second, mode.Key)
	localPath := create(first, mode.Key)
	plainPath := create(second, "listing")
	var local, remote roomInspection
	roomTestRequest(t, ctx, entry, http.MethodGet, remotePath, moderator.AccessToken, "", http.StatusOK, &remote)
	roomTestRequest(t, ctx, worker, http.MethodGet, localPath, moderator.AccessToken, "", http.StatusOK, &local)
	if remote.Epoch == 0 || local.Epoch == remote.Epoch || !remote.StateAvailable || len(remote.State) != 0 || len(remote.Truncated) != 0 ||
		remote.Room.Node.ID != second.node.ID || local.Room.Node.ID != first.node.ID || remote.Room.Name != local.Room.Name ||
		remote.ActorCount != 1 || remote.RecordCount != 2 || projections.Load() != 0 || remote.ActionCatalog != nil || local.ActionCatalog != nil {
		t.Fatalf("inspection summary loaded state or routed a room by its display name: local=%+v remote=%+v", local, remote)
	}
	expand := fmt.Sprintf("%s?state=1&epoch=%d", remotePath, remote.Epoch)
	roomTestRequest(t, ctx, entry, http.MethodGet, expand, owner.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, expand, moderator.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, remotePath+"?state=1", inspector.AccessToken, "", http.StatusBadRequest, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, expand+"&epoch=1", inspector.AccessToken, "", http.StatusBadRequest, nil)
	var stale struct{ Code string }
	roomTestRequest(t, ctx, entry, http.MethodGet, fmt.Sprintf("%s?state=1&epoch=%d", remotePath, local.Epoch),
		inspector.AccessToken, "", http.StatusConflict, &stale)
	if stale.Code != "stale_room_epoch" || projections.Load() != 0 {
		t.Fatalf("stale or unauthorized inspection projected room state: %s calls=%d", stale.Code, projections.Load())
	}
	var expanded roomInspection
	roomTestRequest(t, ctx, entry, http.MethodGet, expand, inspector.AccessToken, "", http.StatusOK, &expanded)
	var fields struct {
		Sample  string
		Visible bool
		Private string
		Detail  map[string]any
	}
	if err := json.Unmarshal(expanded.State, &fields); err != nil || expanded.Room.Node.ID != second.node.ID || expanded.Epoch != remote.Epoch ||
		expanded.Tick < remote.Tick || fields.Sample != fmt.Sprint(expanded.Tick) || fields.Visible || fields.Private != "" ||
		fields.Detail["payload"] != nil || !slices.Equal(expanded.Truncated, []string{"/detail/payload"}) ||
		bytes.Contains(expanded.State, []byte("private-actor-data")) || projections.Load() != 1 {
		t.Fatalf("inspection leaked private state or lost the authoritative tick: %+v %s %v", expanded, expanded.State, err)
	}
	actionPath := fmt.Sprintf("%s?actions=1&epoch=%d", remotePath, remote.Epoch)
	roomTestRequest(t, ctx, entry, http.MethodGet, actionPath, owner.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, actionPath, moderator.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, remotePath+"?actions=1", inspector.AccessToken, "", http.StatusBadRequest, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, actionPath+"&actions=1", inspector.AccessToken, "", http.StatusBadRequest, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, fmt.Sprintf("%s?actions=1&epoch=%d", remotePath, local.Epoch),
		inspector.AccessToken, "", http.StatusConflict, nil)
	var remoteActions, localActions roomInspection
	roomTestRequest(t, ctx, entry, http.MethodGet, actionPath, inspector.AccessToken, "", http.StatusOK, &remoteActions)
	roomTestRequest(t, ctx, worker, http.MethodGet, fmt.Sprintf("%s?actions=1&epoch=%d", localPath, local.Epoch),
		inspector.AccessToken, "", http.StatusOK, &localActions)
	for index, result := range []roomInspection{remoteActions, localActions} {
		catalog := result.ActionCatalog
		if catalog == nil || !catalog.Restricted || len(catalog.Actions) != 2 || catalog.Actions[0].Kind != 7 ||
			catalog.Actions[0].Name != "readiness" || !slices.Equal(catalog.Actions[0].PayloadBytes, []int{0, 4}) ||
			catalog.Actions[1].Kind != uint32(41+index) || catalog.Actions[1].Plugin != "instance-commands" ||
			catalog.Actions[1].PayloadBytes != nil || result.State != nil || projections.Load() != 1 || validations.Load() != 0 {
			t.Fatalf("inspection did not return the actual instance registry or evaluated game code: %+v", result)
		}
	}
	var plain roomInspection
	roomTestRequest(t, ctx, entry, http.MethodGet, plainPath, inspector.AccessToken, "", http.StatusOK, &plain)
	roomTestRequest(t, ctx, entry, http.MethodGet, fmt.Sprintf("%s?state=1&epoch=%d", plainPath, plain.Epoch), inspector.AccessToken, "", http.StatusOK, &plain)
	if plain.StateAvailable || plain.State != nil || projections.Load() != 1 {
		t.Fatalf("inspection opened a mode with no projector: %+v", plain)
	}
	roomTestRequest(t, ctx, entry, http.MethodGet, fmt.Sprintf("%s?actions=1&epoch=%d", plainPath, plain.Epoch),
		inspector.AccessToken, "", http.StatusOK, &plain)
	if plain.ActionCatalog == nil || plain.ActionCatalog.Restricted || plain.ActionCatalog.Actions == nil || len(plain.ActionCatalog.Actions) != 0 {
		t.Fatalf("unregistered world did not expose an empty unrestricted catalog: %+v", plain)
	}
	readOnly, err := store.saveOperatorTemplate(ctx, admin.Identity, staff.Template{Key: rand.Text(), Name: "Room summary",
		Permissions: []string{"rooms.read"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.assignOperatorTemplate(ctx, admin.Identity, inspector.ID, "", readOnly.Key); err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, worker, http.MethodGet, expand, inspector.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, remotePath, inspector.AccessToken, "", http.StatusOK, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, expand, inspector.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, actionPath, inspector.AccessToken, "", http.StatusForbidden, nil)
	if err := second.Close(ctx, remote.Room.ID, owner.ID, false); err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, entry, http.MethodGet, expand, admin.AccessToken, "", http.StatusNotFound, nil)
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() - INTERVAL '1 second' WHERE id = $1`, second.node.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Get(plain.Room.ID); err != nil {
		t.Fatalf("the expired directory fixture should leave the old room in local memory: %v", err)
	}
	roomTestRequest(t, ctx, worker, http.MethodGet, plainPath, admin.AccessToken, "", http.StatusNotFound, nil)
}
