//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestCheckConfigReportsMetricsCredentialWithoutDisclosingIt(t *testing.T) {
	secret := rand.Text() + rand.Text()
	path := writeServeConfig(t, fmt.Sprintf(`{"format_version":1,
		"database":{"name":"fixture","user":"fixture"},"metrics":{"scrape_token":%q}}`, secret))
	var output bytes.Buffer
	if err := checkConfig([]string{"-config", path}, &output); err != nil {
		t.Fatal(err)
	}
	var view struct {
		Configured bool `json:"metrics_scrape_token_configured"`
	}
	if err := json.Unmarshal(output.Bytes(), &view); err != nil || !view.Configured || bytes.Contains(output.Bytes(), []byte(secret)) {
		t.Fatal("check-config omitted or disclosed the metrics credential")
	}
	for _, bad := range []string{"too-short", strings.Repeat("a", 32) + " b", strings.Repeat("a", 257)} {
		badConfig := writeServeConfig(t, fmt.Sprintf(`{"format_version":1,"metrics":{"scrape_token":%q}}`, bad))
		_, err := loadServeSettings([]string{"-config", badConfig})
		if err == nil || !strings.Contains(err.Error(), "metrics.scrape_token") || strings.Contains(err.Error(), bad) {
			t.Fatal("invalid configured metrics credential was accepted or disclosed")
		}
	}
}
