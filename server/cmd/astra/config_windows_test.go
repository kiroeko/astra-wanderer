//go:build windows && amd64

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeServeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server.json")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestServeConfigPrecedenceAndRoomSnapshots(t *testing.T) {
	path := writeServeConfig(t, `{
        "format_version":1,
        "host":{"http":"127.0.0.1:8099","udp":"127.0.0.1:8098","cluster":true,"drain":"4s","dll":"native/from-file.dll","udp_ca":"config/ca.pem"},
        "network":{"poll_interval":"3ms","max_rooms":7,"receive_quota":{"messages_per_second":600,"burst_bytes":8192}},
        "room_defaults":{"ticks_per_second":30,"snapshot_interval_ticks":2,"max_players":4,"rewind_ticks":0},
        "modes":{"farm":{"ticks_per_second":120,"max_players":12}},
        "matchmaking_properties":{"arena":["rating"]},
        "matchmaking_string_properties":{"arena":{"role":["healer","fighter"],"locale":[]}},
        "matchmaking_confirmation_seconds":{"arena":15},
        "storage_indexes":{"profile":[]}
    }`)
	t.Setenv("ASTRA_CONFIG", path)
	c, err := loadServeSettings([]string{"-http", "127.0.0.1:0", "-cluster=false", "-dll", "custom.dll"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Host.effectJournalPath() != filepath.Join(filepath.Dir(path), "state", "effects", "node-6c6f63616c.db") ||
		c.Host.HTTP != "127.0.0.1:0" || c.Host.UDP != "127.0.0.1:8098" || c.Host.Cluster || c.Host.DLL != "custom.dll" ||
		c.Host.UDPCA != filepath.Join(filepath.Dir(path), "config", "ca.pem") || time.Duration(c.Host.Drain) != 4*time.Second {
		t.Fatalf("host flags or file-relative paths lost: %+v", c.Host)
	}
	n := c.Network.config()
	if n.PollInterval != 3*time.Millisecond || n.MaxRooms != 7 || n.JoinTimeout != 5*time.Second || !n.RequireReservations ||
		n.ReceiveQuota.MessagesPerSecond != 600 || n.ReceiveQuota.BurstBytes != 8192 ||
		n.ReceiveQuota.BytesPerSecond != 1<<20 || n.ReceiveQuota.BurstMessages != 256 {
		t.Fatalf("network configuration %+v", n)
	}
	modes := c.catalog.Configs
	if modes["expedition"].MaxPlayers != 4 || modes["arena"].MaxPlayers != 2 || modes["farm"].MaxPlayers != 12 ||
		modes["farm"].TicksPerSecond != 120 || modes["expedition"].TicksPerSecond != 30 || modes["expedition"].SnapshotIntervalTicks != 2 ||
		modes["expedition"].RewindTicks != 0 || len(c.StorageIndexes["profile"]) != 0 || len(c.StorageIndexes["preferences"]) != 1 ||
		len(c.MatchmakingStringProperties["arena"]["role"]) != 2 || c.MatchmakingConfirmationSeconds["arena"] != 15 {
		t.Fatalf("room settings or storage overrides lost: %+v", modes)
	}
	for _, mode := range c.catalog.Modes(nil, nil, nil) {
		want := time.Duration(0)
		if mode.Key == "arena" {
			want = 15 * time.Second
		}
		if actual := mode.Matchmaking.ConfirmationTimeout; actual != want {
			t.Fatalf("mode %s confirmation timeout = %s, want %s", mode.Key, actual, want)
		}
	}
	t.Setenv("ASTRA_CONFIG", filepath.Join(t.TempDir(), "missing.json"))
	if _, err := loadServeSettings([]string{"-config", path}); err != nil {
		t.Fatalf("explicit file did not take precedence: %v", err)
	}
}

func TestServeRejectsInvalidConfigsBeforeOpeningStore(t *testing.T) {
	t.Setenv("ASTRA_POSTGRES_DSN", "")
	for _, tc := range []struct{ name, body string }{
		{"missing version", `{}`}, {"unsupported version", `{"format_version":2}`},
		{"unknown host setting", `{"format_version":1,"host":{"http_bnd":"127.0.0.1:7080"}}`},
		{"unknown role", `{"format_version":1,"host":{"role":"worker","cluster":true}}`},
		{"matcher requires cluster", `{"format_version":1,"host":{"role":"matchmaker"}}`},
		{"room-only requires cluster", `{"format_version":1,"host":{"role":"room"}}`},
		{"unexpected secret", `{"format_version":1,"db_password":"sample"}`},
		{"ambiguous password", `{"format_version":1,"database":{"password":"unused","password_env":"A_TEST_SECRET"}}`},
		{"empty password variable", `{"format_version":1,"database":{"password_env":""}}`},
		{"duration without unit", `{"format_version":1,"host":{"drain":5}}`},
		{"invalid reward deadline", `{"format_version":1,"host":{"reward_commit_timeout":"0s"}}`},
		{"missing effect directory", `{"format_version":1,"host":{"effect_journal_directory":""}}`},
		{"empty effect capacity", `{"format_version":1,"host":{"effect_journal_max_pending":0}}`},
		{"duplicate key", `{"format_version":1,"host":{"node":"a","node":"b"}}`},
		{"null", `{"format_version":1,"network":null}`},
		{"trailing data", `{"format_version":1}{}`},
		{"invalid network", `{"format_version":1,"network":{"max_connections":0}}`},
		{"missing quota rate", `{"format_version":1,"network":{"receive_quota":{"messages_per_second":0}}}`},
		{"message cannot fit in burst", `{"format_version":1,"network":{"receive_quota":{"burst_bytes":1}}}`},
		{"invalid defaults", `{"format_version":1,"room_defaults":{"snapshot_interval_ticks":0}}`},
		{"unknown mode", `{"format_version":1,"modes":{"areen":{}}}`},
		{"unknown override", `{"format_version":1,"modes":{"farm":{"step_ticks":2}}}`},
		{"unknown collection", `{"format_version":1,"storage_indexes":{"typo":[]}}`},
		{"unknown matching mode", `{"format_version":1,"matchmaking_properties":{"typo":["rate"]}}`},
		{"unknown string matching mode", `{"format_version":1,"matchmaking_string_properties":{"typo":{"role":[]}}}`},
		{"invalid string matching property key", `{"format_version":1,"matchmaking_string_properties":{"arena":{"Role":[]}}}`},
		{"duplicate string matching value", `{"format_version":1,"matchmaking_string_properties":{"arena":{"role":["scout","scout"]}}}`},
		{"unknown match confirmation mode", `{"format_version":1,"matchmaking_confirmation_seconds":{"typo":15}}`},
		{"negative match confirmation deadline", `{"format_version":1,"matchmaking_confirmation_seconds":{"arena":-1}}`},
		{"unbounded match confirmation deadline", `{"format_version":1,"matchmaking_confirmation_seconds":{"arena":121}}`},
		{"arena too large", `{"format_version":1,"modes":{"arena":{"max_players":3}}}`},
		{"actors cannot hold guards", `{"format_version":1,"modes":{"expedition":{"max_actors":8}}}`},
		{"override too slow", `{"format_version":1,"modes":{"farm":{"ticks_per_second":0}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadServeSettings([]string{"-config", writeServeConfig(t, tc.body)})
			if err == nil {
				t.Fatal("invalid config accepted")
			}
		})
	}
}

func TestLocalAndExplicitDatabaseFiles(t *testing.T) {
	t.Setenv("ASTRA_CONFIG", "")
	t.Chdir(t.TempDir())
	if err := os.Mkdir("configs", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("configs", "config.local.json"), []byte(
		`{"format_version":1,"database":{"host":"[::1]","name":"sandbox","user":"dev","password":"fixture@:/?"}}`,
	), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := loadServeSettings(nil)
	if err != nil {
		t.Fatal(err)
	}
	missing := func(string) (string, bool) { return "", false }
	db, err := c.Database.connection(missing)
	if err != nil || db.Host != "::1" || db.Port != 5432 || db.Database != "sandbox" || db.User != "dev" || db.Password != "fixture@:/?" || db.TLSConfig != nil {
		t.Fatal("default discovery or structured PostgreSQL credentials failed", err)
	}

	deployment := writeServeConfig(t, `{"format_version":1,"database":{"host":"db.example.invalid","port":5433,"name":"deploy","user":"service","password_env":"TEST_ONLY_PASSWORD"}}`)
	t.Setenv("ASTRA_CONFIG", deployment)
	c, err = loadServeSettings(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Database.connection(missing); err == nil {
		t.Fatal("accepted missing password variable")
	}
	db, err = c.Database.connection(func(key string) (string, bool) { return "env-value", key == "TEST_ONLY_PASSWORD" })
	if err != nil || db.Host != "db.example.invalid" || db.Port != 5433 || db.Database != "deploy" || db.Password != "env-value" ||
		db.TLSConfig == nil || db.TLSConfig.ServerName != db.Host || db.TLSConfig.InsecureSkipVerify {
		t.Fatal("explicit configuration must be isolated from the local file", err)
	}
	db, err = c.Database.connection(func(key string) (string, bool) {
		if key != "ASTRA_POSTGRES_DSN" {
			t.Fatal("DSN override must bypass password lookup")
		}
		return "postgres://temporary:fixture@127.0.0.1:5434/isolated?sslmode=disable&connect_timeout=2", true
	})
	if err != nil || db.Host != "127.0.0.1" || db.Port != 5434 || db.Database != "isolated" || db.ConnectTimeout != 2*time.Second {
		t.Fatal("DSN override or its options were lost", err)
	}
	_, err = c.Database.connection(func(string) (string, bool) { return "invalid-test-secret", true })
	if err == nil || strings.Contains(err.Error(), "invalid-test-secret") {
		t.Fatal("invalid DSN should return a sanitized error")
	}
}

func TestServeShippedExampleAndFilelessDefaults(t *testing.T) {
	t.Setenv("ASTRA_CONFIG", "")
	template, err := os.ReadFile(filepath.Join("..", "..", "configs", "config.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	def, err := loadServeSettings(nil)
	if err != nil {
		t.Fatal(err)
	}
	example, err := loadServeSettings([]string{"-config", writeServeConfig(t, string(template))})
	if err != nil {
		t.Fatal(err)
	}
	a := def.catalog.Configs
	b := example.catalog.Configs
	for key, room := range a {
		if room != b[key] {
			t.Fatalf("shipped example changed %s defaults: %+v vs %+v", key, room, b[key])
		}
	}
	if example.Host.ClusterKeyEnv == nil || *example.Host.ClusterKeyEnv != "ASTRA_CLUSTER_KEY" {
		t.Fatal("example must reference the cluster key by name")
	}
	example.Host.ClusterKeyEnv = nil // The sample spells out the builtin fallback variable.
	// JSON paths are resolved relative to the file, including the builtin path.
	def.Host.EffectJournalDirectory = filepath.Join(filepath.Dir(example.source), def.Host.EffectJournalDirectory)
	if def.Network != example.Network || def.Host != example.Host {
		t.Fatal("example network/host differs from defaults")
	}
}
