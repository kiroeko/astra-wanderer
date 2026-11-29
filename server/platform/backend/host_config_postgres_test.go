package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresHostConfigScopeAndRouting(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	manual := netcode.DefaultRoomConfig()
	manual.RecordIntervalTicks = 0
	first, second, entry, worker := roomTestHostsWithWorker(t, ctx, store, Mode{Key: "manual", Options: netcode.RoomOptions{
		Config: manual, NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil },
	}})
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	moderator := roomTestSession(t, ctx, store, Moderator, "operator")
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	player := roomTestSession(t, ctx, store, Player, "game")
	const path = "/v1/admin/host/config"
	targeted := path + "?node=" + second.node.ID
	roomTestRequest(t, ctx, entry, http.MethodGet, targeted, "", "", 401, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, targeted, player.AccessToken, "", 403, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, targeted, moderator.AccessToken, "", 403, nil)
	var report hostConfigView
	roomTestRequest(t, ctx, entry, http.MethodGet, path, operator.AccessToken, "", 200, &report)
	if report.Node.ID != first.node.ID || report.Source != HostConfigEmbedded || !report.Features.Cluster {
		t.Fatalf("unexpected local effective settings: %+v", report)
	}
	roomTestRequest(t, ctx, entry, http.MethodGet, targeted, operator.AccessToken, "", 200, &report)
	if report.Node.ID != second.node.ID || report.Network.PollInterval != second.network.Limits().PollInterval ||
		len(report.Modes) != 2 || report.Modes[0].Key != "listing" || report.Modes[0].SimulationHz != 60 ||
		report.Modes[0].MoveHz != 30 || report.Modes[0].SnapshotHz != 20 || report.DatabaseMaxConnections != 24 ||
		report.Modes[0].RecordIntervalTicks != 1 || report.Modes[0].RecordHz != 60 ||
		report.Modes[1].Key != "manual" || report.Modes[1].RecordIntervalTicks != 0 || report.Modes[1].RecordHz != 0 {
		t.Fatalf("wrong effective settings for selected runtime: %+v", report)
	}
	var nodes []roomdirectory.Node
	roomTestRequest(t, ctx, entry, http.MethodGet, path+"/nodes", operator.AccessToken, "", 200, &nodes)
	for _, expected := range []string{first.node.ID, second.node.ID} {
		if !slices.ContainsFunc(nodes, func(node roomdirectory.Node) bool { return node.ID == expected }) {
			t.Fatalf("expected live node %s among %+v", expected, nodes)
		}
	}
	const templates = "/v1/admin/acl/templates"
	template := staff.Template{Key: rand.Text(), Name: "Host configuration", Permissions: []string{"hosts.config"}}
	raw, err := json.Marshal(template)
	if err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, entry, http.MethodPost, templates, admin.AccessToken, string(raw), 201, &template)
	assign, err := json.Marshal(map[string]string{"previous": "", "template": template.Key})
	if err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, worker, http.MethodPatch, "/v1/admin/accounts/"+operator.ID+"/access", admin.AccessToken, string(assign), 204, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, targeted, operator.AccessToken, "", 200, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/admin/dashboard", operator.AccessToken, "", 403, nil)
	template.Permissions = []string{}
	raw, err = json.Marshal(template)
	if err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, worker, http.MethodPut, templates+"/"+template.Key, admin.AccessToken, string(raw), 200, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, targeted, operator.AccessToken, "", 403, nil)
	if err := second.ReleaseHost(ctx); err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, entry, http.MethodGet, targeted, admin.AccessToken, "", 503, nil)
}
