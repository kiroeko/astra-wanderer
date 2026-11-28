//go:build windows && amd64

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestCheckConfigReportsEffectiveSettingsWithoutCredentials(t *testing.T) {
	t.Setenv("ASTRA_POSTGRES_DSN", "")
	t.Setenv("ASTRA_REDIS_URL", "rediss://:redis-secret@cache.example.invalid:6380/0")
	path := writeServeConfig(t, `{"format_version":1,
		"database":{"host":"db.example.invalid","name":"preview","user":"game","password":"sensitive-fixture"},
		"host":{"placement":{"region":"cn-east","max_cpu_percent":85.5,"max_memory_percent":90}},
		"smtp":{"enabled":false},"steam":{"enabled":false},
		"network":{"receive_quota":{"burst_messages":128}},
		"gameplay":{"enabled_modes":["arena"]},"modes":{"arena":{"ticks_per_second":30,"snapshot_interval_ticks":2}}}`)
	var output bytes.Buffer
	if err := checkConfig([]string{"-config", path}, &output); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(output.Bytes(), []byte("sensitive-fixture")) {
		t.Fatal("check-config disclosed database credentials")
	}
	if bytes.Contains(output.Bytes(), []byte("redis-secret")) {
		t.Fatal("check-config disclosed Redis credentials")
	}
	var view struct {
		File     string `json:"config_file"`
		Redis    bool   `json:"redis_configured"`
		Database struct{ Address, Name, User string }
		Modes    map[string]struct {
			SnapshotHz float64 `json:"snapshot_hz"`
		}
		Quota struct {
			BurstMessages int `json:"burst_messages"`
		} `json:"receive_quota"`
		Placement struct {
			Region           string  `json:"region"`
			MaxCPUPercent    float64 `json:"max_cpu_percent"`
			MaxMemoryPercent float64 `json:"max_memory_percent"`
		} `json:"host_placement"`
	}
	if err := json.Unmarshal(output.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.File != path || !view.Redis || view.Database.Address != "db.example.invalid:5432" || view.Database.Name != "preview" ||
		view.Database.User != "game" || len(view.Modes) != 1 || view.Modes["arena"].SnapshotHz != 15 ||
		view.Quota.BurstMessages != 128 || view.Placement.Region != "cn-east" ||
		view.Placement.MaxCPUPercent != 85.5 || view.Placement.MaxMemoryPercent != 90 {
		t.Fatalf("incorrect effective configuration: %+v", view)
	}
}

func TestRedisConfigSources(t *testing.T) {
	url := "redis://127.0.0.1:6379/0"
	channel := defaultServeSettings().Redis.Channel
	explicitEnv, missingEnv := "REDIS_DEPLOYMENT_URL", "REDIS_MISSING_URL"
	empty, malformed := "", "https://:redis-secret@cache.example.invalid/"
	t.Setenv("ASTRA_REDIS_URL", url)
	t.Setenv(explicitEnv, url)
	for _, test := range []struct {
		name        string
		url, urlEnv *string
		configured  bool
		invalid     bool
	}{
		{name: "default environment", configured: true},
		{name: "named environment", urlEnv: &explicitEnv, configured: true},
		{name: "inline URL", url: &url, configured: true},
		{name: "explicitly disabled", url: &empty},
		{name: "missing named environment", urlEnv: &missingEnv, invalid: true},
		{name: "invalid scheme", url: &malformed, invalid: true},
		{name: "ambiguous credentials", url: &empty, urlEnv: &explicitEnv, invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			settings := redisSettings{Channel: channel, URL: test.url, URLEnv: test.urlEnv}
			client, err := settings.client(os.LookupEnv)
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
}
