//go:build windows && amd64

package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestCheckConfigReportsEffectiveSettingsWithoutCredentials(t *testing.T) {
	t.Setenv("ASTRA_POSTGRES_DSN", "")
	path := writeServeConfig(t, `{"format_version":1,
		"database":{"host":"db.example.invalid","name":"preview","user":"game","password":"sensitive-fixture"},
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
	var view struct {
		File     string `json:"config_file"`
		Database struct{ Address, Name, User string }
		Modes    map[string]struct {
			SnapshotHz float64 `json:"snapshot_hz"`
		}
		Quota struct {
			BurstMessages int `json:"burst_messages"`
		} `json:"receive_quota"`
	}
	if err := json.Unmarshal(output.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.File != path || view.Database.Address != "db.example.invalid:5432" || view.Database.Name != "preview" ||
		view.Database.User != "game" || len(view.Modes) != 1 || view.Modes["arena"].SnapshotHz != 15 ||
		view.Quota.BurstMessages != 128 {
		t.Fatalf("incorrect effective configuration: %+v", view)
	}
}
