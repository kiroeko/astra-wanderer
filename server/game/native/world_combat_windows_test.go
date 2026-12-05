//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	gamequests "github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/stamina"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresWorldCombatLocksRankAndPartyPerEncounter(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined GNS and C++ bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Second)
	defer cancel()
	store, work, executable, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	ranks := make(exploration.WorldLootTable, exploration.MaxWorldLevel)
	for level := uint32(1); level <= exploration.MaxWorldLevel; level++ {
		ranks[level] = []exploration.LootEntry{{Item: "rank-marker", Probability: 10_000,
			MinQuantity: int64(level) * 2, MaxQuantity: int64(level) * 2}}
	}
	ranks[1] = append(ranks[1], exploration.LootEntry{Item: "rank-direct", Probability: 10_000,
		MinQuantity: 3, MaxQuantity: 3, Direct: true})
	layout := exploration.Layout{Key: "expedition", Name: "Ranked forest", Capacity: 4,
		Bounds: residencyRect(-2_000, -2_000, 12_000, 2_000), DetectionRange: 1_000,
		Guards:         []exploration.Point{{X: 600}, {X: 3_000}, {X: 5_500}, {X: 8_000}},
		GuardSpawnKeys: []string{"entry", "east", "far", "summit"}, OrdinaryGuardRespawnSeconds: 120,
		Drop:      &exploration.Drop{Item: "rank-marker", Quantity: 2},
		GuardLoot: []exploration.GuardLootRule{{Guard: 1, Ranks: ranks}},
		BossRewards: []exploration.BossRewardRule{{Guard: 4, Radius: 1_500, StaminaCost: 40,
			Items: []exploration.Drop{{Item: "summit-reward", Quantity: 1}}}},
		Portals: []exploration.Portal{{Key: "to-cliffs", Name: "Cliffs", Destination: "cliffs", Radius: 900}},
		CollectionNodes: []exploration.CollectionNode{{Key: "rank-cache", Name: "Rank cache", Kind: exploration.CollectionChest,
			Radius: 500, PlayerXP: 10, Reward: exploration.Drop{Item: "cache-marker", Quantity: 1}}}}
	never := uint32(0)
	cliffs := exploration.Layout{Key: "cliffs", Parent: layout.Key, Name: "Cliffs", Capacity: 4,
		Bounds: residencyRect(-2_000, -2_000, 2_000, 2_000), Guards: []exploration.Point{{X: 1_250}, {X: 500}}, DetectionRange: 1_000,
		Drop:           &exploration.Drop{Item: "cliffs-ore", Quantity: 1},
		GuardSpawnKeys: []string{"watch", "hidden"},
		GuardSpawns: map[string]exploration.GuardSpawnRule{"watch": {RespawnSeconds: &never},
			"hidden": {RequiresChest: "cliffs-cache", InitialDelaySeconds: 1}},
		CollectionNodes: []exploration.CollectionNode{{Key: "cliffs-cache", Name: "Cliffs cache", Kind: exploration.CollectionChest,
			Radius: 500, RequiresGuard: "watch", Reward: exploration.Drop{Item: "cliffs-prize", Quantity: 1}}},
		Portals: []exploration.Portal{{Key: "to-forest", Name: "Forest", Destination: layout.Key, Radius: 900}}}
	mapFile := filepath.Join(work, "ranked-forest.json")
	progression := progression.DefaultRules()
	for i := range progression.ExperienceThresholds {
		progression.ExperienceThresholds[i] = int64(i)
	}
	writeJSON := func(path string, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON(mapFile, map[string]any{"format_version": 1, "maps": []exploration.Layout{layout, cliffs}})
	if _, err := exploration.Load(mapFile); err != nil {
		t.Fatal(err)
	}
	writeJSON(config, map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true,
			"cluster_key": rand.Text() + rand.Text(), "dll": dll, "exploration_config": mapFile,
			"effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"enabled_modes": []string{"expedition", cliffs.Key},
			"player_progression": progression}})
	origin, _ := startProductionRecoveryHost(t, ctx, executable, config, work, rand.Text())
	call := func(base, path, token string, input, output any, expected int) {
		t.Helper()
		if status, err := nativeRecoveryHTTP(ctx, base+path, token, input, output); err != nil || status != expected {
			t.Fatalf("%s: HTTP %d, want %d (%v)", path, status, expected, err)
		}
	}
	change := func(base, method, path, token, body string, expected int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != expected {
			t.Fatalf("%s %s returned %d, want %d", method, path, res.StatusCode, expected)
		}
	}
	createPlayer := func(base string) (backend.Session, string) {
		t.Helper()
		username, password := strings.ToLower(rand.Text()), rand.Text()
		profile := registerFixtureCampaignPlayer(t, ctx, store, base, username, password, "Rank explorer",
			json.RawMessage(`{"level":1,"attributes":{"max_health":10000,"move_units_per_tick":120,"attack_damage":200,"attack_range":1500}}`))
		var session backend.Session
		call(base, "/v1/sessions", "", map[string]string{"username": username, "password": password}, &session, http.StatusCreated)
		return session, profile.ID
	}
	player, protagonist := createPlayer(origin)
	var entry struct{ Grant admission.Grant }
	call(origin, "/v1/player-save/continue", player.AccessToken, struct{}{}, &entry, http.StatusOK)
	room := entry.Grant.Room
	sockets := testSockets(t)
	type fighterLink struct {
		endpoint *gns.Endpoint
		conn     netcode.Connection
		welcome  *wire.Welcome
		move     uint64
	}
	join := func(grant admission.Grant) *fighterLink {
		t.Helper()
		endpoint, conn, err := sockets.Dial(grant.Room.Node.UDP, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { endpoint.Close() })
		ticket, err := base64.RawURLEncoding.DecodeString(grant.Ticket)
		if err != nil {
			t.Fatal(err)
		}
		reply := waitForUDP(t, ctx, endpoint, func(event netcode.TransportEvent) bool {
			if event.Kind == netcode.Connected {
				sendUDP(t, endpoint, conn, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
					Version: netcode.ProtocolVersion, Room: grant.Room.ID, Ticket: ticket,
				}}})
			}
			return event.Kind == netcode.Message
		}, func(packet *wire.Packet) bool { return packet.GetWelcome() != nil || packet.GetFailure() != nil })
		welcome := reply.GetWelcome()
		if welcome == nil {
			t.Fatalf("could not enter the real GNS room: %v", reply)
		}
		acknowledgeProductionWelcome(t, endpoint, conn, welcome)
		return &fighterLink{endpoint: endpoint, conn: conn, welcome: welcome}
	}
	guardView := func(snapshot *wire.Snapshot, id netcode.ActorID) *combat.View {
		for _, actor := range snapshot.GetActors() {
			if actor.Id == uint32(id) {
				return combat.ReadView(netcode.ActorState{Data: actor.Data})
			}
		}
		return nil
	}
	assertStrength := func(snapshot *wire.Snapshot, id netcode.ActorID, health, damage int32, drop uint32) {
		t.Helper()
		view := guardView(snapshot, id)
		if view.GetMaxHealth() != health || view.GetAttackDamage() != damage || view.GetGuardDropQuantity() != drop {
			t.Fatalf("guard %d got strength %v, want health %d, damage %d, drop %d", id, view, health, damage, drop)
		}
	}
	owner := join(entry.Grant)
	assertStrength(owner.welcome.Baseline, ArenaNPC, 50, 8, 0)
	readSnapshot := func(link *fighterLink, until func(*wire.Snapshot) bool) *wire.Snapshot {
		t.Helper()
		step, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		return waitForUDP(t, step, link.endpoint, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
			func(packet *wire.Packet) bool { return packet.GetSnapshot() != nil && until(packet.GetSnapshot()) }).GetSnapshot()
	}
	// Leave the hidden starting beacon so the first guard can acquire the solo owner.
	locked := readSnapshot(owner, func(snapshot *wire.Snapshot) bool {
		fighter := controlledFixtureActor(snapshot)
		if fighter == nil {
			return false
		}
		var direction int32
		if fighter.X < 240 {
			direction = 1
		}
		owner.move++
		sendUDP(t, owner.endpoint, owner.conn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
			Epoch: snapshot.Epoch, Sequence: owner.move, X: direction,
		}}})
		return direction == 0 && guardView(snapshot, ArenaNPC).GetAttackReadyTick() > 0
	})
	assertStrength(locked, ArenaNPC, 50, 8, 0)
	second, _ := startProductionRecoveryHost(t, ctx, executable, config, work, rand.Text())
	visitor, visitorCharacter := createPlayer(second)
	giveFixtureVisitAccess(t, ctx, store, progression.ExperienceThresholds[4], player.ID, visitor.ID)
	worldPath := "/v1/personal-worlds/" + room.WorldID
	enter := "/v1/player-save/world-visits/" + player.ID + "/enter"
	change(second, http.MethodPost, "/v1/social/friends/"+visitor.ID+"/request", player.AccessToken, "", http.StatusNoContent)
	change(second, http.MethodPost, "/v1/social/friends/"+player.ID+"/accept", visitor.AccessToken, "", http.StatusNoContent)
	change(second, http.MethodPut, worldPath+"/visit-policy", player.AccessToken, `{"policy":"friends_open"}`, http.StatusOK)
	launchGuest := func() {
		t.Helper()
		var own gameEntry
		call(second, "/v1/player-save/continue", visitor.AccessToken, struct{}{}, &own, http.StatusOK)
		if own.Grant.Room.Owner != visitor.ID {
			t.Fatalf("continuing after a visit did not open the visitor's own world: %+v", own.Grant.Room)
		}
		join(own.Grant)
		waitForEnteredVisitSeat(t, ctx, store.DB(), visitorCharacter, own.Grant.Room.ID)
	}
	launchGuest()
	var guestGrant admission.Grant
	call(second, enter, visitor.AccessToken, struct{}{}, &guestGrant, http.StatusOK)
	if guestGrant.Room.ID != room.ID {
		t.Fatal("the guest entered a different world room")
	}
	guest := join(guestGrant)
	assertStrength(guest.welcome.Baseline, ArenaNPC, 50, 8, 0)
	roomPath := "/v1/rooms/" + room.ID
	call(origin, roomPath+"/collections/rank-cache/claim", visitor.AccessToken,
		map[string]any{"character_id": visitorCharacter, "generation": 1}, nil, http.StatusForbidden)
	call(origin, roomPath+"/collections/rank-cache/claim", player.AccessToken,
		map[string]any{"character_id": protagonist, "generation": 1}, nil, http.StatusOK)
	gate := "/quests/" + progression.BreakthroughQuests[10]
	change(origin, http.MethodPut, "/v1"+gate, player.AccessToken, "", http.StatusOK)
	var quests []gamequests.View
	call(second, "/v1/quests", player.AccessToken, nil, &quests, http.StatusOK)
	index := slices.IndexFunc(quests, func(quest gamequests.View) bool { return quest.Key == progression.BreakthroughQuests[10] })
	if index < 0 {
		t.Fatal("missing breakthrough quest")
	}
	questBody := fmt.Sprintf(`{"character_id":%q,"attempt":%d}`, protagonist, quests[index].Attempt)
	change(origin, http.MethodPut, roomPath+gate+"/participation", player.AccessToken, questBody, http.StatusConflict)
	change(origin, http.MethodDelete, roomPath+"/members/"+visitorCharacter, visitor.AccessToken, "", http.StatusNoContent)
	change(origin, http.MethodPut, roomPath+gate+"/participation", player.AccessToken, questBody, http.StatusOK)
	change(origin, http.MethodPut, roomPath+gate+"/steps/camp/complete", player.AccessToken, questBody, http.StatusOK)
	var save game.PlayerSave
	call(second, "/v1/player-save", player.AccessToken, nil, &save, http.StatusOK)
	if save.WorldLevel != 2 || save.UnlockedWorldLevel != 2 {
		t.Fatalf("the breakthrough did not immediately apply world rank two: %+v", save.WorldProgress)
	}
	launchGuest()
	call(second, enter, visitor.AccessToken, struct{}{}, &guestGrant, http.StatusOK)
	guest = join(guestGrant)
	moveUntil := func(link *fighterLink, id netcode.ActorID, maximum int32) *wire.Snapshot {
		t.Helper()
		return readSnapshot(link, func(snapshot *wire.Snapshot) bool {
			guard := guardView(snapshot, id)
			if guard.GetMaxHealth() == maximum && guard.GetAttackReadyTick() > 0 {
				link.move++
				sendUDP(t, link.endpoint, link.conn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
					Epoch: snapshot.Epoch, Sequence: link.move,
				}}})
				return true
			}
			link.move++
			sendUDP(t, link.endpoint, link.conn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
				Epoch: snapshot.Epoch, Sequence: link.move, X: 1,
			}}})
			return false
		})
	}
	paired := moveUntil(guest, ArenaNPC+1, 78)
	assertStrength(paired, ArenaNPC+1, 78, 9, 3)
	siblingGuest, siblingCharacter := createPlayer(second)
	giveFixtureVisitAccess(t, ctx, store, progression.ExperienceThresholds[4], siblingGuest.ID)
	change(second, http.MethodPost, "/v1/social/friends/"+siblingGuest.ID+"/request", player.AccessToken, "", http.StatusNoContent)
	change(second, http.MethodPost, "/v1/social/friends/"+player.ID+"/accept", siblingGuest.AccessToken, "", http.StatusNoContent)
	var siblingOwn gameEntry
	call(second, "/v1/player-save/continue", siblingGuest.AccessToken, struct{}{}, &siblingOwn, http.StatusOK)
	join(siblingOwn.Grant)
	waitForEnteredVisitSeat(t, ctx, store.DB(), siblingCharacter, siblingOwn.Grant.Room.ID)
	var siblingEntry admission.Grant
	call(second, enter, siblingGuest.AccessToken, struct{}{}, &siblingEntry, http.StatusOK)
	join(siblingEntry)
	travel := func(traveler backend.Session, character, room, portal, key string) admission.Grant {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, second+"/v1/rooms/"+room+"/portals/"+portal,
			strings.NewReader(fmt.Sprintf(`{"character_id":%q}`, character)))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+traveler.AccessToken)
		request.Header.Set("Idempotency-Key", key)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var grant admission.Grant
		if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&grant) != nil {
			t.Fatalf("cross-map travel through %s returned %d", portal, response.StatusCode)
		}
		return grant
	}
	siblingMap := travel(siblingGuest, siblingCharacter, room.ID, "to-cliffs", "ranked-cliffs-out")
	siblingLink := join(siblingMap)
	if guardView(siblingLink.welcome.Baseline, ArenaNPC+1) != nil {
		t.Fatal("the second cliffs guard spawned before its chest opened")
	}
	siblingLink.endpoint.Close()
	awaitRecovery(t, ctx, func() bool {
		var side directory.RoomView
		call(origin, "/v1/rooms/"+siblingMap.Room.ID, siblingGuest.AccessToken, nil, &side, http.StatusOK)
		return side.Reconnecting == 1
	})
	freshSnapshot := func(link *fighterLink, nonce uint64) *wire.Snapshot {
		t.Helper()
		sendUDP(t, link.endpoint, link.conn, &wire.Packet{Body: &wire.Packet_Ping{Ping: &wire.Ping{
			Epoch: link.welcome.Baseline.Epoch, Nonce: nonce,
		}}})
		clock := waitForUDP(t, ctx, link.endpoint, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
			func(packet *wire.Packet) bool { return packet.GetPong().GetNonce() == nonce }).GetPong()
		return readSnapshot(link, func(snapshot *wire.Snapshot) bool { return snapshot.Tick >= clock.ServerTick })
	}
	ready := freshSnapshot(owner, 1337)
	assertStrength(ready, ArenaNPC, 50, 8, 0)
	actorIndex := slices.IndexFunc(ready.Actors, func(actor *wire.Actor) bool { return actor.Id == ready.ControlledActorId })
	if actorIndex < 0 {
		t.Fatal("the owner has no controlled fighter")
	}
	fighter := ready.Actors[actorIndex]
	payload := binary.LittleEndian.AppendUint32(nil, fighter.MotionRevision)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(ArenaNPC))
	sendUDP(t, owner.endpoint, owner.conn, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: ready.Epoch, Sequence: 1, IssuedTick: ready.Tick, Kind: ArenaMelee, ControlledActorId: fighter.Id, Payload: payload,
		View: &wire.RenderView{FromTick: ready.Tick, ToTick: ready.Tick},
	}}})
	result := waitForUDP(t, ctx, owner.endpoint, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
		func(packet *wire.Packet) bool { return packet.GetResult().GetSequence() == 1 }).GetResult()
	if result.Code != wire.ResultCode_RESULT_CODE_APPLIED {
		t.Fatalf("the first guard was not struck: %v", result)
	}
	awaitRecovery(t, ctx, func() bool {
		var count, quantity int
		return store.DB().QueryRowContext(ctx, `SELECT count(*),COALESCE(sum(quantity),0) FROM exploration_drops
			WHERE world_id=$1 AND room_id=$2 AND guard_actor=$3 AND item_key='rank-marker'`, room.WorldID, room.ID, uint32(ArenaNPC)).
			Scan(&count, &quantity) == nil && count == 3 && quantity == 6
	})
	siblingPeer, siblingConn, siblingResume := joinCampaignFixture(t, ctx, sockets, siblingMap, siblingLink.welcome.ResumeToken)
	branch := siblingResume.Baseline
	siblingIndex := slices.IndexFunc(branch.Actors, func(actor *wire.Actor) bool { return actor.Id == branch.ControlledActorId })
	if siblingIndex < 0 {
		t.Fatal("the returning sibling has no fighter")
	}
	siblingFighter := branch.Actors[siblingIndex]
	sidePayload := binary.LittleEndian.AppendUint32(nil, siblingFighter.MotionRevision)
	sidePayload = binary.LittleEndian.AppendUint32(sidePayload, uint32(ArenaNPC))
	sendUDP(t, siblingPeer, siblingConn, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: branch.Epoch, Sequence: 1, IssuedTick: branch.Tick, Kind: ArenaMelee, ControlledActorId: siblingFighter.Id, Payload: sidePayload,
		View: &wire.RenderView{FromTick: branch.Tick, ToTick: branch.Tick},
	}}})
	sideResult := waitForUDP(t, ctx, siblingPeer, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
		func(packet *wire.Packet) bool { return packet.GetResult().GetSequence() == 1 }).GetResult()
	if sideResult.Code != wire.ResultCode_RESULT_CODE_APPLIED {
		t.Fatalf("the linked map strike did not apply: %v fighter=%v guard=%v", sideResult,
			combat.ReadView(netcode.ActorState{Data: siblingFighter.Data}), guardView(branch, ArenaNPC))
	}
	sideAfter := readSnapshot(&fighterLink{endpoint: siblingPeer, conn: siblingConn},
		func(snapshot *wire.Snapshot) bool { return snapshot.Tick >= sideResult.Tick+15 })
	receiptDeadline, stopReceipts := context.WithTimeout(ctx, 5*time.Second)
	defer stopReceipts()
	for receiptDeadline.Err() == nil {
		var count int
		err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM exploration_drops
			WHERE world_id=$1 AND map_key=$2 AND item_key='cliffs-ore' AND quantity=2`, room.WorldID, cliffs.Key).Scan(&count)
		if err != nil {
			t.Fatal(err)
		}
		if count == 3 {
			break
		}
		select {
		case <-receiptDeadline.Done():
			t.Fatalf("linked map defeat stored %d drops, want 3. Fighter (%d,%d): %v, guard before: %v and after: %v",
				count, siblingFighter.X, siblingFighter.Z, combat.ReadView(netcode.ActorState{Data: siblingFighter.Data}),
				guardView(branch, ArenaNPC), guardView(sideAfter, ArenaNPC))
		case <-time.After(30 * time.Millisecond):
		}
	}
	var credited int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM item_stacks
		WHERE character_id IN ($1,$2,$3) AND item_key='rank-direct' AND quantity=3`, protagonist, visitorCharacter, siblingCharacter).Scan(&credited); err != nil || credited != 2 {
		t.Fatalf("the direct reward did not stay with the combat room: %d (%v)", credited, err)
	}
	change(second, http.MethodDelete, worldPath+"/presence/"+visitorCharacter, visitor.AccessToken, "", http.StatusNoContent)
	guest.endpoint.Close()
	change(second, http.MethodDelete, worldPath+"/presence/"+siblingCharacter, siblingGuest.AccessToken, "", http.StatusNoContent)
	siblingPeer.Close()
	var view directory.RoomView
	call(origin, roomPath, player.AccessToken, nil, &view, http.StatusOK)
	if view.Connected != 1 || view.Reconnecting != 0 {
		t.Fatalf("the guest did not release their seat: %+v", view)
	}
	solo := moveUntil(owner, ArenaNPC+2, 63)
	// The previous fight ended when the guard lost its visitor target. The
	// owner's approach starts a new encounter scaled for the remaining seat.
	assertStrength(solo, ArenaNPC+1, 63, 9, 3)
	assertStrength(solo, ArenaNPC+2, 63, 9, 3)
	if _, err := store.DB().ExecContext(ctx, `UPDATE player_saves SET world_change_after=clock_timestamp()-interval '1 second' WHERE account_id=$1`, player.ID); err != nil {
		t.Fatal(err)
	}
	change(second, http.MethodPut, "/v1/player-save/world-level", player.AccessToken, `{"level":1}`, http.StatusOK)
	lowered := moveUntil(owner, ArenaNPC+3, 50)
	assertStrength(lowered, ArenaNPC+2, 50, 8, 2)
	assertStrength(lowered, ArenaNPC+3, 50, 8, 0)
	call(second, "/v1/player-save/continue", siblingGuest.AccessToken, struct{}{}, &siblingOwn, http.StatusOK)
	join(siblingOwn.Grant)
	waitForEnteredVisitSeat(t, ctx, store.DB(), siblingCharacter, siblingOwn.Grant.Room.ID)
	call(second, enter, siblingGuest.AccessToken, struct{}{}, &siblingEntry, http.StatusOK)
	siblingLink = join(siblingEntry)
	returnToPortal := func(link *fighterLink) {
		t.Helper()
		readSnapshot(link, func(snapshot *wire.Snapshot) bool {
			for _, actor := range snapshot.Actors {
				if actor.Id != snapshot.ControlledActorId {
					continue
				}
				var movement int32
				if actor.X > 400 {
					movement = -1
				}
				link.move++
				sendUDP(t, link.endpoint, link.conn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
					Epoch: snapshot.Epoch, Sequence: link.move, X: movement,
				}}})
				return movement == 0
			}
			return false
		})
	}
	returnToPortal(siblingLink)
	siblingMap = travel(siblingGuest, siblingCharacter, room.ID, "to-cliffs", "ranked-cliffs-boss")
	join(siblingMap)
	lowered = freshSnapshot(owner, 1338)

	actorIndex = slices.IndexFunc(lowered.Actors, func(actor *wire.Actor) bool { return actor.Id == lowered.ControlledActorId })
	if actorIndex < 0 {
		t.Fatal("the owner has no fighter for the boss")
	}
	fighter = lowered.Actors[actorIndex]
	payload = binary.LittleEndian.AppendUint32(nil, fighter.MotionRevision)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(ArenaNPC+3))
	sendUDP(t, owner.endpoint, owner.conn, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: lowered.Epoch, Sequence: 2, IssuedTick: lowered.Tick, Kind: ArenaMelee, ControlledActorId: fighter.Id, Payload: payload,
		View: &wire.RenderView{FromTick: lowered.Tick, ToTick: lowered.Tick},
	}}})
	var station string
	awaitRecovery(t, ctx, func() bool {
		return store.DB().QueryRowContext(ctx, "SELECT id FROM world_boss_rewards WHERE room_id=$1", room.ID).Scan(&station) == nil
	})
	var ownDrop, guestDrop, siblingDrop string
	for character, target := range map[string]*string{protagonist: &ownDrop, visitorCharacter: &guestDrop, siblingCharacter: &siblingDrop} {
		if err := store.DB().QueryRowContext(ctx, "SELECT id FROM exploration_drops WHERE room_id=$1 AND character_id=$2 AND guard_actor=$3",
			room.ID, character, uint32(ArenaNPC)).Scan(target); err != nil {
			t.Fatal(err)
		}
	}
	pickup := func(drop string) string { return roomPath + "/loot/" + drop + "/pickup" }
	body := map[string]string{"character_id": protagonist}
	call(origin, pickup(guestDrop), player.AccessToken, body, nil, http.StatusNotFound)
	for range 2 {
		var receipt exploration.PickupReceipt
		call(origin, pickup(ownDrop), player.AccessToken, body, &receipt, http.StatusOK)
		if receipt.ID != ownDrop || receipt.Position.X == fighter.X || receipt.Item.Quantity != 2 {
			t.Fatalf("personal pickup from the other end of the map failed: %+v", receipt)
		}
	}
	statusPath := roomPath + "/exploration?character_id="
	var explorationView game.ExplorationStatus
	call(origin, statusPath+protagonist, player.AccessToken, nil, &explorationView, http.StatusOK)
	if len(explorationView.BossRewards) != 1 || explorationView.BossRewards[0].ID != station {
		t.Fatalf("owner did not see their boss reward: %+v", explorationView.BossRewards)
	}
	rewardPath := roomPath + "/boss-rewards/" + station
	for range 2 {
		change(origin, http.MethodPut, rewardPath, player.AccessToken, fmt.Sprintf(`{"character_id":%q}`, protagonist), http.StatusOK)
	}
	var staminaView stamina.View
	call(second, "/v1/player-save/stamina", player.AccessToken, nil, &staminaView, http.StatusOK)
	if staminaView.Balance != 260 {
		t.Fatalf("boss reward did not charge stamina exactly once: %+v", staminaView)
	}
	siblingBody := fmt.Sprintf(`{"character_id":%q}`, siblingCharacter)
	change(origin, http.MethodPut, "/v1/rooms/"+siblingMap.Room.ID+"/boss-rewards/"+station, siblingGuest.AccessToken, siblingBody, http.StatusNotFound)
	siblingReturn := travel(siblingGuest, siblingCharacter, siblingMap.Room.ID, "to-forest", "ranked-cliffs-back")
	siblingLink = join(siblingReturn)
	call(origin, pickup(siblingDrop), siblingGuest.AccessToken, map[string]string{"character_id": siblingCharacter}, nil, http.StatusOK)
	change(origin, http.MethodPut, rewardPath, siblingGuest.AccessToken, siblingBody, http.StatusConflict)
	point := explorationView.BossRewards[0].Position
	readSnapshot(siblingLink, func(snapshot *wire.Snapshot) bool {
		actor := controlledFixtureActor(snapshot)
		if actor == nil {
			return false
		}
		var movement int32
		if actor.X < point.X-800 {
			movement = 1
		}
		siblingLink.move++
		sendUDP(t, siblingLink.endpoint, siblingLink.conn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
			Epoch: snapshot.Epoch, Sequence: siblingLink.move, X: movement,
		}}})
		return movement == 0
	})
	change(origin, http.MethodPut, rewardPath, siblingGuest.AccessToken, siblingBody, http.StatusOK)
	launchGuest()
	call(second, enter, visitor.AccessToken, struct{}{}, &guestGrant, http.StatusOK)
	join(guestGrant)
	guestBody := `{"character_id":"` + visitorCharacter + `"}`
	change(origin, http.MethodPut, rewardPath, visitor.AccessToken, guestBody, http.StatusNotFound)

	returnToPortal(owner)
	ownerCliffs := travel(player, protagonist, room.ID, "to-cliffs", "ranked-owner-cliffs-cache")
	ownerBranch := join(ownerCliffs)
	if guardView(ownerBranch.welcome.Baseline, ArenaNPC+1) != nil {
		t.Fatal("the unopened chest allowed the second guard to spawn")
	}
	var sideStatus game.ExplorationStatus
	sidePath := "/v1/rooms/" + ownerCliffs.Room.ID
	call(origin, sidePath+"/exploration?character_id="+protagonist, player.AccessToken, nil, &sideStatus, http.StatusOK)
	if len(sideStatus.Nodes) != 1 || !sideStatus.Nodes[0].Ready || sideStatus.Nodes[0].Locked {
		t.Fatalf("the visitor's kill did not unlock the owner's chest: %+v", sideStatus.Nodes)
	}
	call(origin, sidePath+"/collections/cliffs-cache/claim", player.AccessToken,
		map[string]any{"character_id": protagonist, "generation": 1}, nil, http.StatusOK)
	readSnapshot(ownerBranch, func(snapshot *wire.Snapshot) bool {
		return guardView(snapshot, ArenaNPC+1).GetHealth() > 0
	})
	var readyAt, chestOpenedAt, observedAt time.Time
	if err := store.DB().QueryRowContext(ctx, `SELECT a.ready_at,(SELECT min(r.claimed_at) FROM exploration_collection_receipts r
		WHERE r.world_id=a.world_id AND r.map_key=a.map_key AND r.node_key='cliffs-cache'),clock_timestamp()
		FROM exploration_guard_activations a WHERE a.world_id=$1 AND a.map_key=$2 AND a.spawn_key='hidden'`,
		room.WorldID, cliffs.Key).Scan(&readyAt, &chestOpenedAt, &observedAt); err != nil ||
		!readyAt.Equal(chestOpenedAt.Add(time.Second)) || observedAt.Before(readyAt) {
		t.Fatalf("the second spawn did not wait the authored delay after opening: %s / %s / %s (%v)", chestOpenedAt, readyAt, observedAt, err)
	}
}
