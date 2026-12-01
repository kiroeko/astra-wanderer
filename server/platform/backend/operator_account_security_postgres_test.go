package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/accesschanges"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
	"google.golang.org/protobuf/proto"
)

type delayedIdentityVerifier struct {
	external string
	started  chan struct{}
	resume   chan struct{}
}

func (v *delayedIdentityVerifier) VerifyIdentity(ctx context.Context, ticket string) (string, error) {
	if ticket != "delayed-proof" {
		return v.external, nil
	}
	close(v.started)
	select {
	case <-v.resume:
		return v.external, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

type accountSecurityWire struct {
	*lateRoomWire
	disconnected chan netcode.Connection
}

func (transport *accountSecurityWire) Disconnect(connection netcode.Connection, _ bool) {
	transport.disconnected <- connection
}

func (transport *accountSecurityWire) expectDisconnect(t *testing.T, ctx context.Context, expected netcode.Connection) {
	t.Helper()
	select {
	case connection := <-transport.disconnected:
		if connection != expected {
			t.Fatalf("unexpected transport disconnect: got %d, wanted %d", connection, expected)
		}
	case <-ctx.Done():
		t.Fatalf("transport did not disconnect %d", expected)
	}
}

func accountSecurityTestHost(t *testing.T, ctx context.Context, store *Store, cluster string, transports *accountSecurityWire,
	providers []PlatformConfig, dropCleanup *atomic.Bool) (*Rooms, *httptest.Server) {
	t.Helper()
	server := httptest.NewUnstartedServer(nil)
	t.Cleanup(server.Close)
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	network, err := netcode.NewServer(transports, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = network.Close() })
	mode := Mode{Key: "security-fixture", Options: netcode.RoomOptions{Config: netcode.DefaultRoomConfig(),
		NewWorld: func([]byte) (netcode.World, error) { return lateRoomWorld{}, nil }}}
	rooms, err := NewRooms(network, roomdirectory.Node{ID: rand.Text(), API: "http://" + server.Listener.Addr().String(), UDP: "127.0.0.1:7000"}, []Mode{mode})
	if err != nil {
		t.Fatal(err)
	}
	if err := publishTestCluster(ctx, rooms, store, cluster, HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rooms.ReleaseHost(context.Background()) })
	api, err := NewAPI(store, rooms, APIOptions{Platforms: providers, Templates: []CharacterTemplate{
		{Key: "fixture", Name: "Fixture", Initial: json.RawMessage(`{}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	prepareTestPersistence(t, api)
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if dropCleanup != nil && dropCleanup.Load() && strings.HasSuffix(r.URL.Path, roomAccessCleanupSuffix) {
			http.Error(w, "test transport unavailable", http.StatusServiceUnavailable)
			return
		}
		api.ServeHTTP(w, r)
	})
	server.Start()
	go func() { _ = network.Run(ctx) }()
	return rooms, server
}

func accountSecurityRequest(t *testing.T, ctx context.Context, host *httptest.Server, token, method, path, key, body string,
	want int, output any) []byte {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, method, host.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", key)
	response, err := host.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != want {
		t.Fatalf("%s %s returned %d (wanted %d): %s", method, path, response.StatusCode, want, data)
	}
	if output != nil {
		if err := json.Unmarshal(data, output); err != nil {
			t.Fatal(err)
		}
	}
	return data
}

func TestPostgresOperatorGameAccessAcrossHosts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	cluster := rand.Text() + rand.Text()
	wireTransport := func() *accountSecurityWire {
		return &accountSecurityWire{lateRoomWire: newLateRoomWire(), disconnected: make(chan netcode.Connection, 16)}
	}
	transport := wireTransport()
	verifier := &delayedIdentityVerifier{external: "18446744073709551615", started: make(chan struct{}), resume: make(chan struct{})}
	entryRooms, entry := accountSecurityTestHost(t, ctx, store, cluster, wireTransport(), nil, nil)
	var dropCleanup atomic.Bool
	rooms, worker := accountSecurityTestHost(t, ctx, peer, cluster, transport, []PlatformConfig{{Key: "steam", IdentityVerifier: verifier}}, &dropCleanup)
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	denied := roomTestSession(t, ctx, store, Operator, "operator")
	staff := roomTestSession(t, ctx, store, Operator, "operator")
	owner := roomTestSession(t, ctx, store, Player, "game")
	password := rand.Text()
	target, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "Support target", Password: password}, Moderator)
	if err != nil {
		t.Fatal(err)
	}
	passwordSession, err := store.Login(ctx, target.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	operatorSession, err := store.login(ctx, target.Username, password, "operator")
	if err != nil {
		t.Fatal(err)
	}
	const operatorAccount = "/v1/admin/accounts/"
	path := operatorAccount + target.ID
	bindingsPath := path + "/platform-identities"
	unlinkPath := bindingsPath + "/steam"
	revokePath := path + "/game-sessions/revoke"
	for _, fixture := range []struct {
		account Session
		claims  []string
	}{
		{denied, []string{"accounts.read"}},
		{staff, []string{"accounts.identity", revokeGameSessionsPermission}},
	} {
		key := "access-" + strings.ToLower(rand.Text())
		claims, err := json.Marshal(fixture.claims)
		if err != nil {
			t.Fatal(err)
		}
		roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/admin/acl/templates", admin.AccessToken,
			fmt.Sprintf(`{"key":%q,"name":"Account security fixture","permissions":%s}`, key, claims), http.StatusCreated, nil)
		roomTestRequest(t, ctx, worker, http.MethodPatch, operatorAccount+fixture.account.ID+"/access", admin.AccessToken,
			fmt.Sprintf(`{"previous":"","template":%q}`, key), http.StatusNoContent, nil)
	}
	identityPath, sessionPath := "/v1/platforms/steam/identity", "/v1/platforms/steam/sessions"
	roomTestRequest(t, ctx, worker, http.MethodPut, identityPath, passwordSession.AccessToken, `{"ticket":"ordinary-proof"}`, http.StatusNoContent, nil)
	var steam Session
	roomTestRequest(t, ctx, worker, http.MethodPost, sessionPath, "", `{"ticket":"ordinary-proof"}`, http.StatusOK, &steam)
	roomTestRequest(t, ctx, entry, http.MethodGet, bindingsPath, denied.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, bindingsPath, passwordSession.AccessToken, "", http.StatusForbidden, nil)
	type bindingList struct{ Bindings []operatorPlatformBinding }
	var first, enabled bindingList
	roomTestRequest(t, ctx, entry, http.MethodGet, bindingsPath, staff.AccessToken, "", http.StatusOK, &first)
	roomTestRequest(t, ctx, worker, http.MethodGet, bindingsPath, staff.AccessToken, "", http.StatusOK, &enabled)
	if len(first.Bindings) != 1 || first.Bindings[0].Provider != "steam" || first.Bindings[0].ExternalID != verifier.external ||
		first.Bindings[0].Enabled || len(enabled.Bindings) != 1 || !enabled.Bindings[0].Enabled ||
		first.Bindings[0].Revision != enabled.Bindings[0].Revision {
		t.Fatalf("bad cross-host binding visibility: %+v %+v", first, enabled)
	}
	originalBinding := first.Bindings[0]
	created, err := rooms.Create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Account security", Mode: "security-fixture"}, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	local, found := rooms.localRoom(created.ID)
	if !found {
		t.Fatal("authoritative room is missing")
	}
	joinPath := "/v1/rooms/" + created.ID + "/reservations"
	reserve := func(account, token, name string) (Character, admission.Grant) {
		t.Helper()
		character, err := store.CreateCharacter(ctx, account, name, "fixture", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		var grant admission.Grant
		roomTestRequest(t, ctx, entry, http.MethodPost, joinPath, token, fmt.Sprintf(`{"character_id":%q}`, character.ID), http.StatusCreated, &grant)
		return character, grant
	}
	_, steamGrant := reserve(target.ID, steam.AccessToken, "Steam transport")
	passwordCharacter, passwordGrant := reserve(target.ID, passwordSession.AccessToken, "Password transport")
	otherCharacter, otherGrant := reserve(owner.ID, owner.AccessToken, "Surviving peer")
	transport.join(t, ctx, 1, steamGrant)
	transport.join(t, ctx, 2, passwordGrant)
	transport.join(t, ctx, 3, otherGrant)

	unlinkBody := fmt.Sprintf(`{"revision":%q,"reason":"verified support request"}`, originalBinding.Revision)
	key := rand.Text()
	accountSecurityRequest(t, ctx, entry, staff.AccessToken, http.MethodDelete, unlinkPath, key, unlinkBody, http.StatusForbidden, nil)
	requestStarted := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, worker.URL+identityPath, strings.NewReader(`{"ticket":"delayed-proof"}`))
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+steam.AccessToken)
			req.Header.Set("Content-Type", "application/json")
			response, requestErr := worker.Client().Do(req)
			err = requestErr
			if requestErr == nil {
				response.Body.Close()
				if response.StatusCode != http.StatusUnauthorized {
					err = fmt.Errorf("preverified old session linked status=%d", response.StatusCode)
				}
			}
		}
		requestStarted <- err
	}()
	select {
	case <-verifier.started:
	case <-ctx.Done():
		t.Fatal("another host did not enter identity verification")
	}
	var unlink operatorAccessReceipt
	accountSecurityRequest(t, ctx, entry, admin.AccessToken, http.MethodDelete, unlinkPath, key, unlinkBody, http.StatusOK, &unlink)
	close(verifier.resume)
	if err := <-requestStarted; err != nil {
		t.Fatal(err)
	}
	if unlink.RevokedSessions != 1 {
		t.Fatalf("unexpected provider session receipt: %+v", unlink)
	}
	transport.expectDisconnect(t, ctx, 1)
	if !rooms.connectedTo(created.ID, passwordCharacter.ID) || !rooms.connectedTo(created.ID, otherCharacter.ID) {
		t.Fatal("unlink disconnected a different login source or peer")
	}
	roomTestRequest(t, ctx, worker, http.MethodPost, sessionPath, "", `{"ticket":"ordinary-proof"}`, http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/sessions/refresh", "",
		fmt.Sprintf(`{"refresh_token":%q}`, steam.RefreshToken), http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/accounts/me", passwordSession.AccessToken, "", http.StatusOK, nil)
	roomTestRequest(t, ctx, worker, http.MethodPut, identityPath, passwordSession.AccessToken, `{"ticket":"ordinary-proof"}`, http.StatusNoContent, nil)
	accountSecurityRequest(t, ctx, worker, admin.AccessToken, http.MethodDelete, unlinkPath, key, unlinkBody, http.StatusOK, &unlink)
	accountSecurityRequest(t, ctx, worker, admin.AccessToken, http.MethodDelete, unlinkPath, rand.Text(), unlinkBody, http.StatusConflict, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, bindingsPath, staff.AccessToken, "", http.StatusOK, &first)
	if unlink.RevokedSessions != 1 || len(first.Bindings) != 1 || first.Bindings[0].Revision == originalBinding.Revision {
		t.Fatalf("relink was merged with or removed by old request: %+v %+v", first, unlink)
	}

	roomTestRequest(t, ctx, worker, http.MethodPost, sessionPath, "", `{"ticket":"ordinary-proof"}`, http.StatusOK, &steam)
	_, pending := reserve(target.ID, passwordSession.AccessToken, "Pending old admission")
	// A queued document includes the generation even for a party-granted seat
	// that is not tied to an individual game login.
	var queued matchmaking.Status
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/matchmaking", passwordSession.AccessToken,
		fmt.Sprintf(`{"mode":"security-fixture","character_id":%q,"min_players":2}`, passwordCharacter.ID),
		http.StatusCreated, &queued)
	var queuedPayload []byte
	if err := store.db.QueryRowContext(ctx, "SELECT payload FROM match_tickets WHERE id = $1", queued.ID).Scan(&queuedPayload); err != nil {
		t.Fatal(err)
	}
	var queuedData matchmaking.TicketData
	if err := json.Unmarshal(queuedPayload, &queuedData); err != nil {
		t.Fatal(err)
	}
	if len(queuedData.Members) != 1 || queuedData.Members[0].RoomAccess == nil ||
		queuedData.Members[0].RoomAccess.Generation == nil || queuedData.Members[0].RoomAccess.Session != passwordSession.SessionID {
		t.Fatalf("match lost the admission fence: %+v", queuedData.Members)
	}
	const reason = `{"reason":"credential recovery"}`
	revokeKey := rand.Text()
	accountSecurityRequest(t, ctx, entry, denied.AccessToken, http.MethodPost, revokePath, revokeKey, reason, http.StatusForbidden, nil)
	accountSecurityRequest(t, ctx, entry, admin.AccessToken, http.MethodPost, operatorAccount+admin.ID+"/game-sessions/revoke",
		rand.Text(), reason, http.StatusForbidden, nil)
	dropCleanup.Store(true)
	// Place unrelated committed changes ahead of the offline notification.
	// One maintenance pass may consume only a bounded batch.
	if _, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		_, err := tx.ExecContext(ctx, `WITH watermark AS (
			UPDATE live_topics SET revision = revision + $2 WHERE topic = $1 RETURNING revision
		), accounts_fixture AS (
			INSERT INTO accounts (id, username, display_name, password_hash)
			SELECT $3 || '-' || g, md5($3 || '-' || g), 'Unrelated account', ''::bytea
			FROM generate_series(1, $2::integer) AS g RETURNING id
		)
		INSERT INTO room_access_changes (account_id, revision)
		SELECT f.id, watermark.revision - $2 + row_number() OVER (ORDER BY f.id)
		FROM accounts_fixture f CROSS JOIN watermark`, accesschanges.Topic, accesschanges.SweepSize, rand.Text())
		return struct{}{}, err
	}); err != nil {
		t.Fatal(err)
	}
	var revoke operatorAccessReceipt
	accountSecurityRequest(t, ctx, entry, staff.AccessToken, http.MethodPost, revokePath, revokeKey, reason, http.StatusOK, &revoke)
	if revoke.RevokedSessions != 2 || !rooms.connectedTo(created.ID, passwordCharacter.ID) || local.Occupancy().Reserved != 1 {
		t.Fatalf("local fixture did not defer remote cleanup: %+v %+v", revoke, local.Occupancy())
	}
	if err := rooms.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if !rooms.connectedTo(created.ID, passwordCharacter.ID) {
		t.Fatal("maintenance read beyond the bounded change batch")
	}
	if err := rooms.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	transport.expectDisconnect(t, ctx, 2)
	if !rooms.connectedTo(created.ID, otherCharacter.ID) || local.Occupancy().Reserved != 0 {
		t.Fatalf("cleanup failed to remove old reservation and keep the peer: %+v", local.Occupancy())
	}
	passwordCharacter.roomAccess = &admission.AccessRef{Generation: queuedData.Members[0].RoomAccess.Generation}
	if _, err := entryRooms.reserveMatch(ctx, created, []Character{passwordCharacter}); err != ErrForbidden {
		t.Fatalf("account-level queued allocation produced a seat after revocation: %v", err)
	}
	roomTestRequest(t, ctx, worker, http.MethodGet, "/v1/accounts/me", passwordSession.AccessToken, "", http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/accounts/me", steam.AccessToken, "", http.StatusUnauthorized, nil)
	if _, err := peer.Authenticate(ctx, operatorSession.AccessToken); err != nil {
		t.Fatalf("game revocation touched operator scope: %v", err)
	}
	ticket, err := base64.RawURLEncoding.DecodeString(pending.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	packet, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
		Version: netcode.ProtocolVersion, Room: created.ID, Ticket: ticket,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	transport.input <- netcode.TransportEvent{Connection: 4, Kind: netcode.Connected}
	transport.input <- netcode.TransportEvent{Connection: 4, Kind: netcode.Message, Data: packet}
	select {
	case reply := <-transport.output:
		if reply.connection != 4 || reply.packet.GetFailure() == nil {
			t.Fatalf("revoked pending grant still joined: %v", reply.packet)
		}
	case <-ctx.Done():
		t.Fatal("room did not reject old ticket")
	}
	transport.expectDisconnect(t, ctx, 4)
	var newLogin Session
	roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/sessions", "", fmt.Sprintf(`{"username":%q,"password":%q}`, target.Username, password),
		http.StatusCreated, &newLogin)
	var next admission.Grant
	roomTestRequest(t, ctx, entry, http.MethodPost, joinPath, newLogin.AccessToken,
		fmt.Sprintf(`{"character_id":%q}`, passwordCharacter.ID), http.StatusCreated, &next)
	transport.join(t, ctx, 5, next)
	dropCleanup.Store(false)
	accountSecurityRequest(t, ctx, worker, staff.AccessToken, http.MethodPost, revokePath, revokeKey, reason, http.StatusOK, &revoke)
	if revoke.RevokedSessions != 2 || !rooms.connectedTo(created.ID, passwordCharacter.ID) {
		t.Fatalf("a replay severed a replacement session or changed its receipt: %+v", revoke)
	}
	if err := rooms.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if !rooms.connectedTo(created.ID, passwordCharacter.ID) || !rooms.connectedTo(created.ID, otherCharacter.ID) {
		t.Fatal("late durable cleanup severed a new game session")
	}
	execAccountPurgeFixture(t, store, `UPDATE accounts SET password_hash = ''::bytea WHERE id = $1`, target.ID)
	lastCredential := fmt.Sprintf(`{"revision":%q,"reason":"requested account change"}`, first.Bindings[0].Revision)
	rejected := accountSecurityRequest(t, ctx, entry, admin.AccessToken, http.MethodDelete, unlinkPath, rand.Text(), lastCredential, http.StatusConflict, nil)
	if !strings.Contains(string(rejected), "last_login_identity") {
		t.Fatalf("last credential was not protected: %s", rejected)
	}
	var audits []AuditEvent
	for _, action := range []string{"unlink_platform_identity", "revoke_game_sessions"} {
		roomTestRequest(t, ctx, worker, http.MethodGet, "/v1/admin/audit?action="+action+"&target="+target.ID,
			admin.AccessToken, "", http.StatusOK, &audits)
		if len(audits) != 1 || audits[0].Outcome != "success" ||
			strings.Contains(string(audits[0].Details), verifier.external) || strings.Contains(string(audits[0].Details), passwordSession.SessionID) {
			t.Fatalf("session operation audit duplicated or leaked credentials: %+v", audits)
		}
	}
}
