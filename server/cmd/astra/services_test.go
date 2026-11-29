//go:build amd64 && (windows || (linux && cgo))

package main

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestExternalServicesUseExplicitSettings(t *testing.T) {
	cfg, err := loadServeSettings([]string{"-config", writeServeConfig(t, `{
		"format_version":1,
		"host":{"cluster":true,"cluster_key":"abcdefghijklmnopqrstuvwxyzABCDEF"},
		"smtp":{"enabled":true,"address":"mail.example.test:587","from":"sender@example.test","user":"relay","password":"fixture-password"},
		"steam":{"enabled":true,"app_id":12345,"web_key":"fixture-key","products":{"11":{"currency":"USD","amount":199,"gold":17}}}
	}`)})
	if err != nil {
		t.Fatal(err)
	}
	services, err := cfg.externalServices()
	if err != nil || services.clusterKey != "abcdefghijklmnopqrstuvwxyzABCDEF" || services.resetSender == nil || services.verifyEmailSender == nil ||
		len(services.platforms) != 1 || services.platforms[0].IdentityVerifier == nil || services.platforms[0].PurchaseVerifier == nil ||
		services.platforms[0].Products["11"].Gold != 17 {
		t.Fatal("configured services did not resolve", err)
	}

	cfg, err = loadServeSettings([]string{"-config", writeServeConfig(t, `{
		"format_version":1,"host":{"cluster":false,"cluster_key":"unused"},
		"smtp":{"enabled":false,"password":"unused"},"steam":{"enabled":false,"web_key":"unused"}
	}`)})
	if err != nil {
		t.Fatal(err)
	}
	services, err = cfg.externalServices()
	if err != nil || services.clusterKey != "" || services.resetSender != nil || services.verifyEmailSender != nil || len(services.platforms) != 0 {
		t.Fatal("disabled services were initialized", err)
	}
}

func TestSteamWithoutProductsSupportsIdentityAndReconciliation(t *testing.T) {
	cfg, err := loadServeSettings([]string{"-config", writeServeConfig(t, `{
		"format_version":1,
		"steam":{"enabled":true,"app_id":12345,"web_key":"fixture-key"}
	}`)})
	if err != nil {
		t.Fatal(err)
	}
	services, err := cfg.externalServices()
	if err != nil || len(services.platforms) != 1 || services.platforms[0].IdentityVerifier == nil ||
		services.platforms[0].OrderVerifier == nil || services.platforms[0].PurchaseVerifier != nil {
		t.Fatalf("Steam without products must keep identity and reconciliation available: %v", err)
	}
}

func TestOperatorFactorKeyConfiguration(t *testing.T) {
	config := defaultServeSettings()
	config.Host.OperatorMFAKey = base64.StdEncoding.EncodeToString(make([]byte, 32))
	services, err := config.externalServices()
	if err != nil || services.operatorMFA == nil {
		t.Fatal("configured operator factor key was not initialized", err)
	}
	const invalid = "fixture-credential"
	config.Host.OperatorMFAKey = invalid
	_, err = config.externalServices()
	if err == nil || strings.Contains(err.Error(), invalid) {
		t.Fatal("invalid operator factor key must return a sanitized error", err)
	}
	config.Host.OperatorMFAKey = ""
	if services, err := config.externalServices(); err != nil || services.operatorMFA != nil {
		t.Fatal("operator verification must stay disabled without a configured key", err)
	}
}

func TestExternalServicesIgnoreOldEnvironmentAndRejectOldFields(t *testing.T) {
	for key, value := range map[string]string{
		"ASTRA_CLUSTER_KEY":  strings.Repeat("x", 32),
		"ASTRA_SMTP_ADDRESS": "mail.example.test:587", "ASTRA_SMTP_FROM": "sender@example.test",
		"ASTRA_STEAM_APP_ID": "12345", "ASTRA_STEAM_WEB_KEY": "fixture-key",
		"ASTRA_STEAM_PRODUCTS":   `{"11":{"currency":"GBP","amount":199,"gold":23}}`,
		"ASTRA_OPERATOR_MFA_KEY": base64.StdEncoding.EncodeToString(make([]byte, 32)),
	} {
		t.Setenv(key, value)
	}
	cfg := defaultServeSettings()
	services, err := cfg.externalServices()
	if err != nil || services.resetSender != nil || services.verifyEmailSender != nil || len(services.platforms) != 0 || services.operatorMFA != nil {
		t.Fatal("JSON defaults unexpectedly enabled services", err)
	}
	for _, body := range []string{
		`"host":{"cluster":true}`,
		`"host":{"cluster":true,"cluster_key":"short"}`,
		`"host":{"cluster_key_env":"ASTRA_CLUSTER_KEY"}`,
		`"host":{"operator_mfa_key_env":"ASTRA_OPERATOR_MFA_KEY"}`,
		`"smtp":{"enabled":true}`,
		`"smtp":{"password_env":"ASTRA_SMTP_PASSWORD"}`,
		`"smtp":{"enabled":true,"address":"bad"}`,
		`"steam":{"enabled":true}`,
		`"steam":{"enabled":true,"products":{"11":{"amount":1,"gold":10}}}`,
		`"steam":{"web_key_env":"ASTRA_STEAM_WEB_KEY"}`,
	} {
		cfg, err := loadServeSettings([]string{"-config", writeServeConfig(t, `{"format_version":1,`+body+`}`)})
		if err == nil {
			_, err = cfg.externalServices()
		}
		if err == nil || strings.Contains(err.Error(), "fixture-key") {
			t.Fatal("invalid service settings must return a sanitized error", err)
		}
	}
}
