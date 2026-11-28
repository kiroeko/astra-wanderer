//go:build windows && amd64

package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

type envLookup func(string) (string, bool)

func valueOrEnv(value *string, fallback string, lookup envLookup) string {
	if value != nil {
		return *value
	}
	if fallback == "" {
		return ""
	}
	v, _ := lookup(fallback)
	return v
}

func validateSecret(field string, value, env *string) error {
	if value != nil && env != nil {
		return fmt.Errorf("choose %s or %s_env", field, field)
	}
	if env != nil && (*env == "" || strings.ContainsAny(*env, "=\x00") || strings.TrimSpace(*env) != *env) {
		return fmt.Errorf("%s_env requires an environment variable name", field)
	}
	return nil
}

func secretValue(field string, value, env *string, fallback string, lookup envLookup) (string, error) {
	if env != nil {
		secret, ok := lookup(*env)
		if !ok {
			return "", fmt.Errorf("environment variable named by %s_env is unset", field)
		}
		return secret, nil
	}
	return valueOrEnv(value, fallback, lookup), nil
}

type smtpSettings struct {
	Enabled     bool    `json:"enabled"`
	Address     *string `json:"address"`
	From        *string `json:"from"`
	User        *string `json:"user"`
	Password    *string `json:"password"`
	PasswordEnv *string `json:"password_env"`
}

func (s smtpSettings) sender(lookup envLookup) (backend.PasswordResetSender, error) {
	if !s.Enabled {
		return nil, nil
	}
	address := valueOrEnv(s.Address, "ASTRA_SMTP_ADDRESS", lookup)
	password, err := secretValue("smtp.password", s.Password, s.PasswordEnv, "ASTRA_SMTP_PASSWORD", lookup)
	if err != nil {
		return nil, err
	}
	return backend.NewSMTPResetSender(address, valueOrEnv(s.From, "ASTRA_SMTP_FROM", lookup),
		valueOrEnv(s.User, "ASTRA_SMTP_USER", lookup), password)
}

type steamSettings struct {
	Enabled   bool                               `json:"enabled"`
	AppID     *json.Number                       `json:"app_id"`
	WebKey    *string                            `json:"web_key"`
	WebKeyEnv *string                            `json:"web_key_env"`
	Products  map[string]backend.PlatformProduct `json:"products"`
}

func (s steamSettings) platforms(lookup envLookup) ([]backend.PlatformConfig, error) {
	if !s.Enabled {
		return nil, nil
	}
	var app string
	if s.AppID != nil {
		app = s.AppID.String()
	} else {
		app, _ = lookup("ASTRA_STEAM_APP_ID")
	}
	key, err := secretValue("steam.web_key", s.WebKey, s.WebKeyEnv, "ASTRA_STEAM_WEB_KEY", lookup)
	if err != nil {
		return nil, err
	}
	products := s.Products
	if products == nil {
		if catalog, _ := lookup("ASTRA_STEAM_PRODUCTS"); catalog != "" {
			if err := json.Unmarshal([]byte(catalog), &products); err != nil || len(products) == 0 {
				return nil, errors.New("invalid ASTRA_STEAM_PRODUCTS catalogue")
			}
		}
	}
	steam, err := backend.NewSteamVerifier(app, key)
	if err != nil {
		return nil, errors.New("Steam requires a valid application ID and Web API key")
	}
	if err := backend.ValidatePlatformProducts(products); err != nil {
		return nil, errors.New("invalid Steam catalogue price, currency or reward")
	}
	return []backend.PlatformConfig{{Key: "steam", Verifier: steam, Products: products}}, nil
}

type externalServices struct {
	clusterKey  string
	operatorMFA *backend.OperatorMFA
	resetSender backend.PasswordResetSender
	platforms   []backend.PlatformConfig
}

func (c serveSettings) externalServices(lookup envLookup) (externalServices, error) {
	var services externalServices
	var err error
	mfaKey, err := secretValue("host.operator_mfa_key", nil, c.Host.OperatorMFAKeyEnv, "ASTRA_OPERATOR_MFA_KEY", lookup)
	if err != nil {
		return services, err
	}
	if mfaKey != "" || c.Host.OperatorMFAKeyEnv != nil {
		key, decodeErr := base64.StdEncoding.Strict().DecodeString(mfaKey)
		if decodeErr != nil || len(key) != 32 {
			return services, errors.New("operator MFA key must contain 32 bytes encoded as standard Base64")
		}
		services.operatorMFA, err = backend.NewOperatorMFA(key)
		clear(key)
		if err != nil {
			return services, err
		}
	}
	if c.Host.Cluster {
		services.clusterKey, err = secretValue("host.cluster_key", c.Host.ClusterKey, c.Host.ClusterKeyEnv, "ASTRA_CLUSTER_KEY", lookup)
		if err != nil {
			return services, err
		}
		if !backend.ValidClusterKey(services.clusterKey) {
			return services, errors.New("cluster mode requires a 32 to 256 byte shared key")
		}
	}
	services.resetSender, err = c.SMTP.sender(lookup)
	if err != nil {
		return services, err
	}
	services.platforms, err = c.Steam.platforms(lookup)
	return services, err
}
