//go:build windows && amd64

package main

import (
	"strings"
	"testing"
)

func TestExternalServicesUseExplicitSettings(t *testing.T) {
	cfg, err := loadServeSettings([]string{"-config", writeServeConfig(t, `{
		"format_version":1,
		"host":{"cluster":true,"cluster_key":"abcdefghijklmnopqrstuvwxyzABCDEF"},
		"smtp":{"enabled":true,"address":"mail.example.test:587","from":"sender@example.test","user":"relay","password_env":"TEST_RELAY_SECRET"},
		"steam":{"enabled":true,"app_id":12345,"web_key":"fixture-key","products":{"11":{"currency":"USD","amount":199,"gold":17}}}
	}`)})
	if err != nil {
		t.Fatal(err)
	}
	services, err := cfg.externalServices(func(key string) (string, bool) {
		if key != "TEST_RELAY_SECRET" {
			t.Fatalf("explicit values caused an extra environment lookup: %s", key)
		}
		return "fixture-password", true
	})
	if err != nil || services.clusterKey != "abcdefghijklmnopqrstuvwxyzABCDEF" || services.resetSender == nil ||
		len(services.platforms) != 1 || services.platforms[0].Products["11"].Gold != 17 {
		t.Fatal("configured services did not resolve", err)
	}

	cfg, err = loadServeSettings([]string{"-config", writeServeConfig(t, `{
		"format_version":1,"host":{"cluster":false,"cluster_key_env":"MISSING"},
		"smtp":{"enabled":false,"password_env":"MISSING"},"steam":{"enabled":false,"web_key_env":"MISSING"}
	}`)})
	if err != nil {
		t.Fatal(err)
	}
	services, err = cfg.externalServices(func(string) (string, bool) {
		t.Fatal("disabled services must skip credential lookups")
		return "", false
	})
	if err != nil || services.clusterKey != "" || services.resetSender != nil || len(services.platforms) != 0 {
		t.Fatal("disabled services were initialized", err)
	}
}

func TestExternalServicesRequireOptInAndResolveCredentials(t *testing.T) {
	env := map[string]string{
		"ASTRA_CLUSTER_KEY":  strings.Repeat("x", 32),
		"ASTRA_SMTP_ADDRESS": "mail.example.test:587", "ASTRA_SMTP_FROM": "sender@example.test",
		"ASTRA_STEAM_APP_ID": "12345", "ASTRA_STEAM_WEB_KEY": "fixture-key",
		"ASTRA_STEAM_PRODUCTS": `{"11":{"currency":"GBP","amount":199,"gold":23}}`,
	}
	lookup := func(key string) (string, bool) { value, ok := env[key]; return value, ok }
	cfg := defaultServeSettings()
	services, err := cfg.externalServices(lookup)
	if err != nil || services.resetSender != nil || len(services.platforms) != 0 {
		t.Fatal("credentials must not enable external services", err)
	}
	cfg.Host.Cluster, cfg.SMTP.Enabled, cfg.Steam.Enabled = true, true, true
	services, err = cfg.externalServices(lookup)
	if err != nil || services.clusterKey != env["ASTRA_CLUSTER_KEY"] || services.resetSender == nil ||
		len(services.platforms) != 1 || services.platforms[0].Products["11"].Gold != 23 {
		t.Fatal("enabled service environment failed", err)
	}
	for _, body := range []string{
		`"host":{"cluster":true,"cluster_key":"short"}`,
		`"smtp":{"enabled":true,"password_env":"UNSET"}`,
		`"smtp":{"enabled":true,"address":"bad"}`,
		`"steam":{"enabled":true,"app_id":0}`,
		`"steam":{"enabled":true,"products":{"11":{"amount":1,"gold":10}}}`,
		`"steam":{"web_key":"unused","web_key_env":"TEST_KEY"}`,
	} {
		cfg, err := loadServeSettings([]string{"-config", writeServeConfig(t, `{"format_version":1,`+body+`}`)})
		if err == nil {
			_, err = cfg.externalServices(lookup)
		}
		if err == nil || strings.Contains(err.Error(), env["ASTRA_STEAM_WEB_KEY"]) {
			t.Fatal("invalid service settings must return a sanitized error", err)
		}
	}
}
