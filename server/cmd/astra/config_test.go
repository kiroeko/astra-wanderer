//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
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
        "room_defaults":{"ticks_per_second":30,"snapshot_interval_ticks":2,"record_interval_ticks":6,"record_projection_interval_ticks":4,"max_players":4,"rewind_ticks":0},
        "modes":{"farm":{"ticks_per_second":120,"record_interval_ticks":0,"record_projection_interval_ticks":0,"max_players":12}},
        "matchmaking_properties":{"arena":["rating"]},
        "matchmaking_string_properties":{"arena":{"role":["healer","fighter"],"locale":[]}},
        "matchmaking_confirmation_seconds":{"arena":15},
        "matchmaking_wait_stages":{"arena":[{"after_seconds":0,"preferred_players":2,"max_level_gap":0},{"after_seconds":12,"preferred_players":0}]},
        "storage_indexes":{"profile":[]}
    }`)
	c, err := loadServeSettings([]string{"-config", path, "-http", "127.0.0.1:0", "-cluster=false", "-dll", "custom.dll"})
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
	modes := c.catalog.RoomConfigs()
	if modes["expedition"].MaxPlayers != 4 || modes["arena"].MaxPlayers != 2 || modes["farm"].MaxPlayers != 12 ||
		modes["farm"].TicksPerSecond != 120 || modes["expedition"].TicksPerSecond != 30 || modes["expedition"].SnapshotIntervalTicks != 2 ||
		modes["expedition"].RecordIntervalTicks != 6 || modes["farm"].RecordIntervalTicks != 0 ||
		modes["expedition"].RecordProjectionIntervalTicks != 4 || modes["farm"].RecordProjectionIntervalTicks != 0 ||
		modes["expedition"].RewindTicks != 0 || len(c.StorageIndexes["profile"]) != 0 || len(c.StorageIndexes["preferences"]) != 1 ||
		len(c.MatchmakingStringProperties["arena"]["role"]) != 2 || c.MatchmakingConfirmationSeconds["arena"] != 15 {
		t.Fatalf("room settings or storage overrides lost: %+v", modes)
	}
	for _, mode := range c.catalog.Modes(nil, nil, nil) {
		want := time.Duration(0)
		if mode.Key == "arena" {
			want = 15 * time.Second
		} else if mode.Key == "forest-trial" {
			want = 30 * time.Second
		}
		if actual := mode.Matchmaking.ConfirmationTimeout; actual != want {
			t.Fatalf("mode %s confirmation timeout = %s, want %s", mode.Key, actual, want)
		}
		if stages := mode.Matchmaking.WaitStages; mode.Key == "arena" {
			if len(stages) != 2 || stages[0].PreferredPlayers != 2 || stages[0].MaxLevelGap == nil || *stages[0].MaxLevelGap != 0 ||
				stages[1].AfterSeconds != 12 || stages[1].PreferredPlayers != 0 || stages[1].MaxLevelGap != nil {
				t.Fatalf("arena lost staged matchmaking policy: %+v", stages)
			}
		} else if mode.PlayerEntry == backend.ActivityPlayerRoom {
			if len(stages) != 1 || stages[0] != (backend.MatchWaitStage{}) || mode.ActivityPlayers != 2 {
				t.Fatalf("%s did not use its own default activity minimum: %+v", mode.Key, stages)
			}
		} else if len(stages) != 0 {
			t.Fatalf("mode %s inherited arena stages: %+v", mode.Key, stages)
		}
	}
}

func TestExpeditionSeatsFollowStartupConfiguration(t *testing.T) {
	read := func(body string) serveSettings {
		t.Helper()
		settings, err := loadServeSettings([]string{"-config", writeServeConfig(t, body)})
		if err != nil {
			t.Fatal(err)
		}
		return settings
	}
	defaultSettings := read(`{"format_version":1}`)
	if defaultSettings.catalog.RoomConfigs()["expedition"].MaxPlayers != 8 || defaultSettings.catalog.RoomConfigs()["forest-chamber"].MaxPlayers != 2 {
		t.Fatal("default forest or stone chamber seat count changed")
	}
	const configured = `{"format_version":1,"database":{"name":"preview","user":"game"},
		"modes":{"expedition":{"max_players":16},"forest-chamber":{"max_players":3}}}`
	settings := read(configured)
	capacities := map[string]int{"expedition": 16, "forest-chamber": 3}
	for _, mode := range settings.catalog.Definitions() {
		want := capacities[mode.Key]
		if want == 0 {
			continue
		}
		var published exploration.Layout
		if err := json.Unmarshal(mode.Options.Initial, &published); err != nil || published.Capacity != want ||
			mode.Options.Config.MaxPlayers != want {
			t.Fatalf("%s seat count disagrees between admission and native room data: %+v, %v", mode.Key, published, err)
		}
	}
	if settings.roomFingerprints["expedition"] == defaultSettings.roomFingerprints["expedition"] ||
		settings.roomFingerprints["arena"] != defaultSettings.roomFingerprints["arena"] {
		t.Fatal("seat capacity should affect only the matching expedition family fingerprint")
	}
	var output bytes.Buffer
	if err := checkConfig([]string{"-config", writeServeConfig(t, configured)}, &output); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Modes map[string]struct {
			MaxPlayers int `json:"max_players"`
		} `json:"modes"`
	}
	if err := json.Unmarshal(output.Bytes(), &report); err != nil || report.Modes["expedition"].MaxPlayers != 16 ||
		report.Modes["forest-chamber"].MaxPlayers != 3 {
		t.Fatalf("check-config did not report the configured capacity: %+v, %v", report.Modes, err)
	}
	boundary := read(`{"format_version":1,"modes":{"expedition":{"max_players":32,"max_actors":112},"forest-chamber":{"max_players":1}}}`)
	forest, chamber := boundary.catalog.RoomConfigs()["expedition"], boundary.catalog.RoomConfigs()["forest-chamber"]
	if forest.MaxPlayers != 32 || forest.MaxEventsPerTick <= 32 || chamber.MaxPlayers != 1 {
		t.Fatalf("expected custom seat counts and sufficient combat budget: %+v", boundary.catalog.RoomConfigs())
	}
}

func TestServeRejectsInvalidConfigsBeforeOpeningStore(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"missing version", `{}`}, {"unsupported version", `{"format_version":2}`},
		{"unknown host setting", `{"format_version":1,"host":{"http_bnd":"127.0.0.1:7080"}}`},
		{"unknown role", `{"format_version":1,"host":{"role":"worker","cluster":true}}`},
		{"matcher requires cluster", `{"format_version":1,"host":{"role":"matchmaker"}}`},
		{"room-only requires cluster", `{"format_version":1,"host":{"role":"room"}}`},
		{"unexpected secret", `{"format_version":1,"db_password":"sample"}`},
		{"obsolete database password key", `{"format_version":1,"database":{"password_env":"A_TEST_SECRET"}}`},
		{"mixed database forms", `{"format_version":1,"database":{"dsn":"fixture","password":""}}`},
		{"empty database dsn", `{"format_version":1,"database":{"dsn":""}}`},
		{"duplicate administrator key", `{"format_version":1,"administrators":[{"username":"a","password":"a","password":"b"}]}`},
		{"unknown administrator field", `{"format_version":1,"administrators":[{"password_env":"A_TEST_SECRET"}]}`},
		{"duration without unit", `{"format_version":1,"host":{"drain":5}}`},
		{"invalid reward deadline", `{"format_version":1,"host":{"reward_commit_timeout":"0s"}}`},
		{"missing effect directory", `{"format_version":1,"host":{"effect_journal_directory":""}}`},
		{"empty effect capacity", `{"format_version":1,"host":{"effect_journal_max_pending":0}}`},
		{"duplicate key", `{"format_version":1,"host":{"node":"a","node":"b"}}`},
		{"null", `{"format_version":1,"network":null}`},
		{"unknown pool field", `{"format_version":1,"database":{"pool":{"max_connectons":12}}}`},
		{"too few open connections", `{"format_version":1,"database":{"pool":{"max_open_connections":5}}}`},
		{"idle exceeds open limit", `{"format_version":1,"database":{"pool":{"max_open_connections":6,"max_idle_connections":8}}}`},
		{"negative idle limit", `{"format_version":1,"database":{"pool":{"max_idle_connections":-1}}}`},
		{"negative connection lifetime", `{"format_version":1,"database":{"pool":{"max_lifetime":"-1s"}}}`},
		{"pool duration without unit", `{"format_version":1,"database":{"pool":{"max_idle_time":5}}}`},
		{"mixed DSN credentials with pool", `{"format_version":1,"database":{"dsn":"host=127.0.0.1 dbname=fixture","host":"localhost","pool":{}}}`},
		{"trailing data", `{"format_version":1}{}`},
		{"invalid network", `{"format_version":1,"network":{"max_connections":0}}`},
		{"missing quota rate", `{"format_version":1,"network":{"receive_quota":{"messages_per_second":0}}}`},
		{"message cannot fit in burst", `{"format_version":1,"network":{"receive_quota":{"burst_bytes":1}}}`},
		{"complete snapshot cannot fit in burst", `{"format_version":1,"network":{"send_budget":{"realtime_burst_bytes":65536}}}`},
		{"record-dependent event batch cannot fit in burst", `{"format_version":1,"network":{"send_budget":{"state_burst_bytes":24576}}}`},
		{"record-dependent event batch cannot fit in native lane", `{"format_version":1,"network":{"send_budget":{"native_state_pending_bytes":24576}}}`},
		{"control buffer reserve too small", `{"format_version":1,"network":{"send_budget":{"native_control_reserve_bytes":32768}}}`},
		{"invalid defaults", `{"format_version":1,"room_defaults":{"snapshot_interval_ticks":0}}`},
		{"negative record interval", `{"format_version":1,"room_defaults":{"record_interval_ticks":-1}}`},
		{"record interval overflows uint32", `{"format_version":1,"modes":{"farm":{"record_interval_ticks":4294967296}}}`},
		{"negative record projection interval", `{"format_version":1,"room_defaults":{"record_projection_interval_ticks":-1}}`},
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
		{"unknown match wait mode", `{"format_version":1,"matchmaking_wait_stages":{"typo":[{"after_seconds":0,"preferred_players":2}]}}`},
		{"match wait begins late", `{"format_version":1,"matchmaking_wait_stages":{"arena":[{"after_seconds":5,"preferred_players":2}]}}`},
		{"match wait target exceeds mode capacity", `{"format_version":1,"matchmaking_wait_stages":{"arena":[{"after_seconds":0,"preferred_players":3}]}}`},
		{"match wait becomes stricter", `{"format_version":1,"matchmaking_wait_stages":{"arena":[{"after_seconds":0,"preferred_players":2},{"after_seconds":5,"preferred_players":0,"max_level_gap":1}]}}`},
		{"unknown match wait field", `{"format_version":1,"matchmaking_wait_stages":{"arena":[{"after_seconds":0,"prefered_players":2}]}}`},
		{"arena too large", `{"format_version":1,"modes":{"arena":{"max_players":3}}}`},
		{"expedition exceeds room seat budget", `{"format_version":1,"modes":{"expedition":{"max_players":65,"max_actors":66}}}`},
		{"expedition without seats", `{"format_version":1,"modes":{"expedition":{"max_players":0}}}`},
		{"actors cannot hold guards", `{"format_version":1,"modes":{"expedition":{"max_actors":8}}}`},
		{"actors cannot hold both forest guard types", `{"format_version":1,"modes":{"expedition":{"max_actors":9}}}`},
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
	t.Setenv("ASTRA_CONFIG", filepath.Join(t.TempDir(), "missing.json"))
	t.Setenv("ASTRA_POSTGRES_DSN", "ignored-old-dsn")
	t.Setenv("ASTRA_POSTGRES_PASSWORD", "ignored-old-password")
	t.Setenv("PGPASSWORD", "ignored-libpq-password")
	t.Setenv("PGSSLROOTCERT", "ignored-libpq-certificate")
	t.Chdir(t.TempDir())
	if err := os.Mkdir("configs", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("configs", "config.local.json"), []byte(
		`{"format_version":1,"database":{"host":"[::1]","name":"sandbox","user":"dev","password":"fixture +@:/?"}}`,
	), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := loadServeSettings(nil)
	if err != nil {
		t.Fatal(err)
	}
	db, err := c.Database.connection()
	if err != nil || db.Host != "::1" || db.Port != 5432 || db.Database != "sandbox" || db.User != "dev" || db.Password != "fixture +@:/?" || db.TLSConfig != nil {
		t.Fatal("default discovery or structured PostgreSQL credentials failed", err)
	}
	c.Database.Password = ""
	db, err = c.Database.connection()
	if err != nil || db.Password != "" {
		t.Fatal("driver defaults changed the structured JSON password", err)
	}

	deployment := writeServeConfig(t, `{"format_version":1,"database":{"host":"db.example.invalid","port":5433,"name":"deploy","user":"service","password":"fixture-value"}}`)
	c, err = loadServeSettings([]string{"-config", deployment})
	if err != nil {
		t.Fatal(err)
	}
	db, err = c.Database.connection()
	if err != nil || db.Host != "db.example.invalid" || db.Port != 5433 || db.Database != "deploy" || db.Password != "fixture-value" ||
		db.TLSConfig == nil || db.TLSConfig.ServerName != db.Host || db.TLSConfig.InsecureSkipVerify {
		t.Fatal("explicit configuration must be isolated from the local file", err)
	}
	t.Setenv("PGSSLROOTCERT", "")
	for _, source := range []string{
		`{"format_version":1,"database":{"dsn":"postgres://temporary:fixture@127.0.0.1:5434/isolated?sslmode=disable&connect_timeout=2&application_name=fixture"}}`,
		`{"format_version":1,"database":{"dsn":"host=127.0.0.1 port=5434 user=temporary password=fixture dbname=isolated sslmode=disable connect_timeout=2 application_name=fixture"}}`,
	} {
		c, err := loadServeSettings([]string{"-config", writeServeConfig(t, source)})
		if err != nil {
			t.Fatal(err)
		}
		db, err := c.Database.connection()
		if err != nil || db.Host != "127.0.0.1" || db.Port != 5434 || db.Database != "isolated" ||
			db.ConnectTimeout != 2*time.Second || db.RuntimeParams["application_name"] != "fixture" {
			t.Fatal("configured DSN options were lost", err)
		}
	}
	invalid := "invalid-test-secret"
	_, err = (databaseSettings{DSN: &invalid}).connection()
	if err == nil || strings.Contains(err.Error(), "invalid-test-secret") {
		t.Fatal("invalid DSN should return a sanitized error")
	}
}

func TestCommandPostgreSQLJSONOnly(t *testing.T) {
	// Re-enter the executable's startup boundary in a separate process.
	if args := flag.Args(); len(args) > 0 && args[0] == "astra-process" {
		os.Args = append(os.Args[:1], args[1:]...)
		main()
		os.Exit(0)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	appData := t.TempDir()
	profile := filepath.Join(appData, "postgresql")
	if err := os.Mkdir(profile, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "root.crt"), []byte("an invalid implicit CA file"), 0600); err != nil {
		t.Fatal(err)
	}
	runWithPoisonedEnvironment := func(command, dsn string) []byte {
		t.Helper()
		settings, err := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn}})
		if err != nil {
			t.Fatal(err)
		}
		path := writeServeConfig(t, string(settings))
		child := exec.CommandContext(t.Context(), executable, "-test.run=^"+t.Name()+"$", "--", "astra-process", command, "-config", path)
		child.Env = append(os.Environ(), "APPDATA="+appData,
			"PGSERVICE=missing-fixture", "PGSERVICEFILE="+filepath.Join(profile, "missing.conf"),
			"PGSSLROOTCERT="+filepath.Join(profile, "missing.crt"), "PGSSLCERTMODE=", "PGOPTIONS=-c invalid_fixture_guc=1",
			"PGPASSWORD=unused-environment-password", "PGCONNECT_TIMEOUT=not-a-number")
		output, err := child.CombinedOutput()
		if err != nil {
			t.Fatalf("%s with inherited libpq variables failed: %v\n%s", command, err, output)
		}
		return output
	}
	const preview = "postgres://preview-user:fixture@127.0.0.1:5433/preview?sslmode=verify-full"
	var summary struct {
		Database struct{ Address, Name, User string }
	}
	if err := json.Unmarshal(runWithPoisonedEnvironment("check-config", preview), &summary); err != nil ||
		summary.Database.Address != "127.0.0.1:5433" || summary.Database.Name != "preview" || summary.Database.User != "preview-user" {
		t.Fatalf("unexpected JSON-only configuration summary: %+v (%v)", summary, err)
	}
	if dsn := os.Getenv("ASTRA_TEST_POSTGRES_DSN"); dsn != "" {
		runWithPoisonedEnvironment("init-db", dsn)
	}
}

func TestExplicitDatabaseDSNPreservesHostsAndOverrides(t *testing.T) {
	dsn := "postgresql://fixture:question?mark@[::1]:5433,127.0.0.1:5434/preview?sslmode=disable"
	config, err := (databaseSettings{DSN: &dsn}).connection()
	if err != nil || config.Host != "::1" || config.Port != 5433 || config.Password != "question?mark" ||
		len(config.Fallbacks) != 1 || config.Fallbacks[0].Host != "127.0.0.1" || config.Fallbacks[0].Port != 5434 {
		t.Fatal("explicit DSN did not preserve IPv6 host order and authority", err)
	}
	for _, input := range []string{
		"postgres://fixture@127.0.0.1/preview?sslmode=verify-full&sslrootcert=missing-astra-ca.crt",
		"user=fixture host=127.0.0.1 dbname=preview sslmode=verify-full sslrootcert=missing-astra-ca.crt",
	} {
		if _, err := (databaseSettings{DSN: &input}).connection(); err == nil {
			t.Fatal("an explicit root certificate setting was ignored")
		}
	}
}

func TestServeShippedExampleAndFilelessDefaults(t *testing.T) {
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
	a := def.catalog.RoomConfigs()
	b := example.catalog.RoomConfigs()
	for key, room := range a {
		if room != b[key] {
			t.Fatalf("shipped example changed %s defaults: %+v vs %+v", key, room, b[key])
		}
	}
	if example.Host.ClusterKey != "" || example.Host.OperatorMFAKey != "" || len(example.Administrators) != 0 || example.Database.Password != "" {
		t.Fatal("example must not contain enabled credentials")
	}
	// JSON paths are resolved relative to the file, including the builtin path.
	def.Host.EffectJournalDirectory = filepath.Join(filepath.Dir(example.source), def.Host.EffectJournalDirectory)
	if def.Network != example.Network || !reflect.DeepEqual(def.Host, example.Host) {
		t.Fatal("example network/host differs from defaults")
	}
	if def.Database.Pool.effective() != example.Database.Pool.effective() {
		t.Fatal("example PostgreSQL pool differs from defaults")
	}
}

func TestDatabasePoolInheritsIdleBudgetAtSmallerOpenLimit(t *testing.T) {
	path := writeServeConfig(t, `{"format_version":1,"database":{"dsn":"host=127.0.0.1 dbname=pool-fixture","pool":{"max_open_connections":6}}}`)
	settings, err := loadServeSettings([]string{"-config", path})
	if err != nil {
		t.Fatal(err)
	}
	pool := settings.Database.Pool.effective()
	if pool.MaxOpenConnections != 6 || pool.MaxIdleConnections != 6 ||
		pool.MaxIdleTime != 5*time.Minute || pool.MaxLifetime != 30*time.Minute {
		t.Fatalf("unexpected inherited database pool: %+v", pool)
	}
}
