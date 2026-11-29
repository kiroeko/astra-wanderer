//go:build amd64 && (windows || (linux && cgo))

package main

import (
	"encoding/base64"
	"errors"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

type smtpSettings struct {
	Enabled  bool   `json:"enabled"`
	Address  string `json:"address"`
	From     string `json:"from"`
	User     string `json:"user"`
	Password string `json:"password"`
}

func (s smtpSettings) sender() (backend.PasswordResetSender, error) {
	if !s.Enabled {
		return nil, nil
	}
	return backend.NewSMTPResetSender(s.Address, s.From, s.User, s.Password)
}

func (s smtpSettings) verificationSender() (backend.EmailVerificationSender, error) {
	if !s.Enabled {
		return nil, nil
	}
	return backend.NewSMTPEmailVerificationSender(s.Address, s.From, s.User, s.Password)
}

type steamSettings struct {
	Enabled  bool                               `json:"enabled"`
	AppID    uint32                             `json:"app_id"`
	WebKey   string                             `json:"web_key"`
	Products map[string]backend.PlatformProduct `json:"products"`
}

func (s steamSettings) platforms() ([]backend.PlatformConfig, error) {
	if !s.Enabled {
		return nil, nil
	}
	steam, err := backend.NewSteamVerifier(strconv.FormatUint(uint64(s.AppID), 10), s.WebKey)
	if err != nil {
		return nil, errors.New("Steam requires a valid application ID and Web API key")
	}
	if err := backend.ValidatePlatformProducts(s.Products); err != nil {
		return nil, errors.New("invalid Steam catalogue price, currency or reward")
	}
	config := backend.PlatformConfig{Key: "steam", IdentityVerifier: steam, OrderVerifier: steam, Products: s.Products}
	if len(s.Products) > 0 {
		config.PurchaseVerifier = steam
	}
	return []backend.PlatformConfig{config}, nil
}

type externalServices struct {
	clusterKey        string
	operatorMFA       *backend.OperatorMFA
	resetSender       backend.PasswordResetSender
	verifyEmailSender backend.EmailVerificationSender
	platforms         []backend.PlatformConfig
}

func (c serveSettings) externalServices() (externalServices, error) {
	var services externalServices
	var err error
	if c.Host.OperatorMFAKey != "" {
		key, decodeErr := base64.StdEncoding.Strict().DecodeString(c.Host.OperatorMFAKey)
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
		if !backend.ValidClusterKey(c.Host.ClusterKey) {
			return services, errors.New("cluster mode requires a 32 to 256 byte shared key")
		}
		services.clusterKey = c.Host.ClusterKey
	}
	services.resetSender, err = c.SMTP.sender()
	if err != nil {
		return services, err
	}
	services.verifyEmailSender, err = c.SMTP.verificationSender()
	if err != nil {
		return services, err
	}
	services.platforms, err = c.Steam.platforms()
	return services, err
}
