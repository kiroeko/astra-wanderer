//go:build windows && amd64

package native

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresManagedArenaRecoversAcrossSignedProductionHosts(t *testing.T) {
	dsn, dll, managed := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dsn == "" || dll == "" || managed == "" {
		t.Skip("run the PostgreSQL fixture with --client and the built native bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Second)
	defer cancel()
	store, err := backend.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := game.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	binary := buildProductionRecoveryHost(t, ctx, work)
	authority := filepath.Join(work, "authority.pem")
	if err := backend.GenerateUDPAuthority(authority); err != nil {
		t.Fatal(err)
	}
	configuration := filepath.Join(work, "config.json")
	settings, err := json.Marshal(map[string]any{
		"format_version": 1,
		"database":       map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true,
			"cluster_key": rand.Text() + rand.Text(), "dll": dll, "udp_ca": authority,
			"effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"arena_recovery": true, "enabled_modes": []string{"arena"}, "special_room_modes": []string{"arena"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configuration, settings, 0600); err != nil {
		t.Fatal(err)
	}
	origin, source := startProductionRecoveryHost(t, ctx, binary, configuration, work, rand.Text())

	var players [ArenaPlayerCapacity]productionArenaParticipant
	var characters [ArenaPlayerCapacity]backend.Character
	for i, damage := range [ArenaPlayerCapacity]int{60, 12} {
		player := &players[i]
		player.Lead = i == 0
		player.Username, player.Password = strings.ToLower(rand.Text()), rand.Text()
		data := json.RawMessage(fmt.Sprintf(`{"level":1,"positions":{"arena":{"x":2500,"z":0}},"attributes":{"max_health":10000,"attack_damage":%d,"attack_range":1200}}`, damage))
		characters[i] = registerFixtureCampaignPlayer(t, ctx, store, origin, player.Username, player.Password, "Recovery fighter", data)
		player.Character = characters[i].ID
	}

	session, err := store.Login(ctx, players[0].Username, players[0].Password)
	if err != nil {
		t.Fatal(err)
	}
	var room roomdirectory.RoomView
	if code, err := nativeRecoveryHTTP(ctx, origin+"/v1/rooms", session.AccessToken,
		roomdirectory.CreateRoom{Name: "Recover the signed arena", Mode: "arena"}, &room); err != nil || code != http.StatusCreated {
		t.Fatalf("create arena: %d %v", code, err)
	}
	// The managed player signs in as the owner and retires the creation login.
	// Read public room occupancy with a different account that never takes a seat.
	viewerName, viewerPassword := strings.ToLower(rand.Text()), rand.Text()
	registerFixtureCampaignPlayer(t, ctx, store, origin, viewerName, viewerPassword, "Recovery observer", nil)
	viewer, err := store.Login(ctx, viewerName, viewerPassword)
	if err != nil {
		t.Fatal(err)
	}
	survivor, _ := startProductionRecoveryHost(t, ctx, binary, configuration, work, rand.Text())
	var clients [ArenaPlayerCapacity]*productionArenaClient
	var seats [ArenaPlayerCapacity][]uint64
	for i, player := range players {
		player.Origin, player.Room = survivor, room.ID
		clients[i] = newProductionArenaClient(t, ctx, managed, player)
		seats[i] = clients[i].read("JOINED", 2)
	}
	if seats[0][0] == seats[1][0] || seats[0][1] != seats[1][1] {
		t.Fatalf("expected distinct actor IDs and a shared room epoch: %v", seats)
	}
	var saved uint64
	awaitRecovery(t, ctx, func() bool {
		return store.DB().QueryRowContext(ctx, `SELECT tick FROM hosted_room_checkpoints WHERE room_id = $1`, room.ID).Scan(&saved) == nil
	})

	lead, partner := clients[0], clients[1]
	partner.write("HIT")
	wounded := partner.read("HIT", 1)[0]
	lead.write("BUFF %d", wounded)
	buff := lead.read("BUFF", 2)
	awaitRecovery(t, ctx, func() bool {
		err := store.DB().QueryRowContext(ctx, `SELECT tick FROM hosted_room_checkpoints WHERE room_id = $1`, room.ID).Scan(&saved)
		return err == nil && saved >= buff[0]
	})
	if saved+14 >= buff[1] {
		t.Fatalf("the saved arena tick %d did not leave a recovery window before buff expiry %d", saved, buff[1])
	}
	lead.write("ADVANCE %d", saved)
	sourceTick := lead.read("CRASH", 1)[0]
	crashed := time.Now()
	if err := source.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = source.Wait()
	lead.write("CRASHED")
	// Let both clients finish discovery and certificate setup before measuring
	// the stagger between their real signed UDP connections.
	lead.read("DIAL_READY", 0)
	partner.read("DIAL_READY", 0)
	lead.write("DIAL")
	var reached roomdirectory.RoomView
	awaitRecovery(t, ctx, func() bool {
		status, err := nativeRecoveryHTTP(ctx, survivor+"/v1/rooms/"+room.ID, viewer.AccessToken, nil, &reached)
		return err == nil && status == http.StatusOK && reached.Node.ID != room.Node.ID &&
			reached.Connected == 1 && reached.Reconnecting == 1
	})
	const dialSkew = time.Second
	select {
	case <-time.After(dialSkew):
	case <-ctx.Done():
		t.Fatal("timed out during the deliberate partner reconnect delay")
	}
	partner.write("DIAL")
	for i, client := range clients {
		resumed := client.read("RESUMED", 6)
		if resumed[0] != saved+1 || resumed[1] != seats[i][0] || resumed[2] != seats[i][1] || resumed[3] != wounded ||
			(i == 0 && (resumed[0] >= sourceTick || resumed[4] != buff[1])) {
			t.Fatalf("the managed seat %d diverged from the durable room %s: %v (source tick %d, checkpoint %d)",
				i+1, room.ID, resumed, sourceTick, saved)
		}
	}
	t.Logf("both C# clients auto-resumed signed GNS at tick %d after %s with a deliberate %s gap, checkpoint %d and source tick %d",
		saved+1, time.Since(crashed).Round(time.Millisecond), dialSkew, saved, sourceTick)
	lead.write("FINISH")
	lead.read("WON", 0)

	var results int
	var resultTick, checkpointTick uint64
	awaitRecovery(t, ctx, func() bool {
		err := store.DB().QueryRowContext(ctx, `SELECT count(*), max(r.tick), max(c.tick) FROM room_reward_results r
			JOIN hosted_room_checkpoints c ON r.room_id = c.room_id AND r.room_epoch = c.room_epoch
			WHERE r.room_id = $1 AND r.committed_at IS NOT NULL`, room.ID).Scan(&results, &resultTick, &checkpointTick)
		return err == nil && resultTick > saved && checkpointTick >= resultTick
	})
	if results != 1 {
		t.Fatalf("expected exactly one paid result, found %d", results)
	}
	for _, character := range characters {
		bag, err := store.Inventory(ctx, character.AccountID, character.ID)
		if err != nil {
			t.Fatal(err)
		}
		if bag.Currencies[backend.GoldCurrency] != 25 || len(bag.Items) != 1 || bag.Items[0].Quantity != 1 {
			t.Fatalf("the original fighter %s was not paid once: %+v", character.ID, bag)
		}
	}
	for _, client := range clients {
		client.write("STOP")
		client.finish()
	}
}

type productionArenaParticipant struct {
	Origin, Room, Character, Username, Password string
	Lead                                        bool
}

type productionArenaClient struct {
	t       *testing.T
	command *exec.Cmd
	input   io.WriteCloser
	output  *bufio.Scanner
	errors  bytes.Buffer
}

func newProductionArenaClient(t *testing.T, ctx context.Context, managed string, player productionArenaParticipant) *productionArenaClient {
	return startProductionManagedClient(t, ctx, managed, "production-arena-recovery", player)
}

func startProductionManagedClient(t *testing.T, ctx context.Context, managed, scenario string, inputData any) *productionArenaClient {
	t.Helper()
	command := exec.CommandContext(ctx, "dotnet", managed, scenario)
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	client := &productionArenaClient{t: t, command: command, input: input, output: bufio.NewScanner(output)}
	command.Stderr = &client.errors
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = input.Close()
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
		if t.Failed() && client.errors.Len() > 0 {
			t.Logf("managed player: %s", &client.errors)
		}
	})
	if err := json.NewEncoder(input).Encode(inputData); err != nil {
		t.Fatal(err)
	}
	return client
}

func (p *productionArenaClient) write(format string, args ...any) {
	p.t.Helper()
	if _, err := fmt.Fprintf(p.input, format+"\n", args...); err != nil {
		p.t.Fatal(err)
	}
}

func (p *productionArenaClient) read(marker string, count int) []uint64 {
	p.t.Helper()
	fields := p.readFields(marker, count)
	values := make([]uint64, len(fields))
	for i, field := range fields {
		parsed, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			p.t.Fatal(err)
		}
		values[i] = parsed
	}
	return values
}

func (p *productionArenaClient) readFields(marker string, count int) []string {
	p.t.Helper()
	for p.output.Scan() {
		line := p.output.Text()
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != marker {
			p.t.Log(line)
			continue
		}
		if len(fields) != count+1 {
			p.t.Fatalf("invalid managed test message %q", line)
		}
		return fields[1:]
	}
	err := p.command.Wait()
	p.t.Fatalf("waiting for managed %s: %v / %v", marker, p.output.Err(), err)
	return nil
}

func (p *productionArenaClient) finish() {
	p.t.Helper()
	_ = p.input.Close()
	for p.output.Scan() {
		p.t.Log(p.output.Text())
	}
	if err := p.command.Wait(); err != nil {
		p.t.Fatalf("managed acceptance: %v", err)
	}
}
