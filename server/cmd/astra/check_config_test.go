//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestPublicRoomDirectoryRequiresClusterAndReportsProvider(t *testing.T) {
	var output bytes.Buffer
	clusterKey := strings.Repeat("k", 40)
	for _, check := range []struct{ name, host, redis, provider string }{
		{"standalone", `{}`, `{}`, "memory"},
		{"cluster", `{"cluster":true,"cluster_key":"` + clusterKey + `"}`, `{}`, "postgresql"},
		{"redis", `{"cluster":true,"cluster_key":"` + clusterKey + `"}`, `{"url":"redis://127.0.0.1:6379/0","public_room_directory":true}`, "redis"},
		{"missing Redis URL", `{"cluster":true,"cluster_key":"` + clusterKey + `"}`, `{"public_room_directory":true}`, ""},
		{"Redis in standalone", `{}`, `{"url":"redis://127.0.0.1:6379/0","public_room_directory":true}`, ""},
	} {
		t.Run(check.name, func(t *testing.T) {
			config := `{"format_version":1,"database":{"name":"preview","user":"game"},"host":` + check.host + `,"redis":` + check.redis + `}`
			output.Reset()
			err := checkConfig([]string{"-config", writeServeConfig(t, config)}, &output)
			if check.provider == "" {
				if err == nil || !strings.Contains(err.Error(), "redis.public_room_directory requires") {
					t.Fatalf("invalid cache settings: %v", err)
				}
				return
			}
			var report struct {
				Provider string `json:"public_room_directory"`
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(output.Bytes(), &report); err != nil || report.Provider != check.provider {
				t.Fatalf("public directory provider %q, want %q: %v", report.Provider, check.provider, err)
			}
		})
	}
}

func TestCheckConfigReportsEffectiveSettingsWithoutCredentials(t *testing.T) {
	path := writeServeConfig(t, `{"format_version":1,
		"database":{"host":"db.example.invalid","name":"preview","user":"game","password":"sensitive-fixture",
			"pool":{"max_open_connections":16,"max_idle_connections":0,"max_idle_time":"0s","max_lifetime":"15m"}},
		"redis":{"url":"rediss://:redis-secret@cache.example.invalid:6380/0"},
		"administrators":[{"username":"operations-fixture","display_name":"Secret name","password":"admin-fixture-secret"}],
		"host":{"cpu_profiling":true,"placement":{"region":"cn-east","max_cpu_percent":85.5,"max_memory_percent":90}},
		"smtp":{"enabled":false},"steam":{"enabled":false},
		"network":{"receive_quota":{"burst_messages":128},"send_budget":{"state_bytes_per_second":131072}},
		"gameplay":{"enabled_modes":["arena","farm"]},
		"matchmaking_wait_stages":{"arena":[{"after_seconds":0,"preferred_players":2,"max_level_gap":0},{"after_seconds":9,"preferred_players":0}]},
		"modes":{"arena":{"ticks_per_second":30,"snapshot_interval_ticks":2,"record_interval_ticks":75},"farm":{"record_interval_ticks":0,"record_projection_interval_ticks":5}}}`)
	var output bytes.Buffer
	if err := checkConfig([]string{"-config", path}, &output); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"sensitive-fixture", "redis-secret", "operations-fixture", "Secret name", "admin-fixture-secret", "administrators"} {
		if bytes.Contains(output.Bytes(), []byte(secret)) {
			t.Fatal("check-config disclosed private configuration", secret)
		}
	}
	var view struct {
		File         string `json:"config_file"`
		Redis        bool   `json:"redis_configured"`
		CPUProfiling bool   `json:"cpu_profiling_enabled"`
		Database     struct {
			Address, Name, User string
			Pool                struct {
				MaxOpenConnections int    `json:"max_open_connections"`
				MaxIdleConnections *int   `json:"max_idle_connections"`
				MaxIdleTime        string `json:"max_idle_time"`
				MaxLifetime        string `json:"max_lifetime"`
			} `json:"pool"`
		}
		Modes map[string]struct {
			SnapshotHz                    float64  `json:"snapshot_hz"`
			RecordIntervalTicks           *uint32  `json:"record_interval_ticks"`
			RecordHz                      *float64 `json:"record_hz"`
			RecordProjectionIntervalTicks uint32   `json:"record_projection_interval_ticks"`
			RecordProjectionHz            float64  `json:"record_projection_hz"`
			MatchmakingWaitStages         []struct {
				AfterSeconds     int  `json:"after_seconds"`
				PreferredPlayers int  `json:"preferred_players"`
				MaxLevelGap      *int `json:"max_level_gap"`
			} `json:"matchmaking_wait_stages"`
		}
		Quota struct {
			BurstMessages int `json:"burst_messages"`
		} `json:"receive_quota"`
		SplitReliableLanes bool `json:"split_reliable_lanes"`
		SendBudget         struct {
			StateBytesPerSecond       int `json:"state_bytes_per_second"`
			NativeControlReserveBytes int `json:"native_control_reserve_bytes"`
		} `json:"send_budget"`
		Placement struct {
			Region           string  `json:"region"`
			MaxCPUPercent    float64 `json:"max_cpu_percent"`
			MaxMemoryPercent float64 `json:"max_memory_percent"`
		} `json:"host_placement"`
	}
	if err := json.Unmarshal(output.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	arena, farm := view.Modes["arena"], view.Modes["farm"]
	if view.File != path || !view.Redis || !view.CPUProfiling || view.Database.Address != "db.example.invalid:5432" || view.Database.Name != "preview" ||
		view.Database.User != "game" || len(view.Modes) != 2 || arena.SnapshotHz != 15 ||
		view.Quota.BurstMessages != 128 || view.Placement.Region != "cn-east" ||
		view.Placement.MaxCPUPercent != 85.5 || view.Placement.MaxMemoryPercent != 90 {
		t.Fatalf("incorrect effective configuration: %+v", view)
	}
	if !view.SplitReliableLanes || view.SendBudget.StateBytesPerSecond != 131072 || view.SendBudget.NativeControlReserveBytes != 65536 {
		t.Fatalf("incorrect effective network send settings: %+v", view.SendBudget)
	}
	pool := view.Database.Pool
	if pool.MaxOpenConnections != 16 || pool.MaxIdleConnections == nil || *pool.MaxIdleConnections != 0 ||
		pool.MaxIdleTime != "0s" || pool.MaxLifetime != "15m0s" {
		t.Fatalf("incorrect effective database pool: %+v", pool)
	}
	if arena.RecordIntervalTicks == nil || *arena.RecordIntervalTicks != 75 || arena.RecordHz == nil || *arena.RecordHz != 0.4 ||
		farm.RecordIntervalTicks == nil || *farm.RecordIntervalTicks != 0 || farm.RecordHz == nil || *farm.RecordHz != 0 ||
		arena.RecordProjectionIntervalTicks != 0 || arena.RecordProjectionHz != 0.4 ||
		farm.RecordProjectionIntervalTicks != 5 || farm.RecordProjectionHz != 12 {
		t.Fatalf("incorrect effective record publication rates: %s", output.String())
	}
	stages := arena.MatchmakingWaitStages
	if len(stages) != 2 || stages[0].AfterSeconds != 0 || stages[0].PreferredPlayers != 2 ||
		stages[0].MaxLevelGap == nil || *stages[0].MaxLevelGap != 0 || stages[1].AfterSeconds != 9 ||
		stages[1].PreferredPlayers != 0 || stages[1].MaxLevelGap != nil || len(farm.MatchmakingWaitStages) != 0 {
		t.Fatalf("incorrect staged matchmaking settings: %s", output.String())
	}
}

func TestRedisConfigSources(t *testing.T) {
	const url = "redis://127.0.0.1:6379/0"
	channel := defaultServeSettings().Redis.Channel
	t.Setenv("ASTRA_REDIS_URL", url)
	for _, test := range []struct {
		name       string
		url        string
		configured bool
		invalid    bool
	}{
		{name: "old environment ignored"},
		{name: "inline URL", url: url, configured: true},
		{name: "invalid scheme", url: "https://:redis-secret@cache.example.invalid/", invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			settings := redisSettings{Channel: channel, URL: test.url}
			client, err := settings.client(false)
			if client != nil {
				defer client.Close()
			}
			if (client != nil) != test.configured || (err != nil) != test.invalid {
				t.Fatalf("configured=%v, error=%v", client != nil, err)
			}
			if err != nil && strings.Contains(err.Error(), "redis-secret") {
				t.Fatal("validation disclosed credentials")
			}
		})
	}
	if _, err := loadServeSettings([]string{"-config", writeServeConfig(t, `{"format_version":1,"redis":{"url_env":"ASTRA_REDIS_URL"}}`)}); err == nil {
		t.Fatal("accepted obsolete Redis environment setting")
	}
}
