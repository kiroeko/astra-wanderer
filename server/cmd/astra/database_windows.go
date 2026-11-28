//go:build windows && amd64

package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

type databaseSettings struct {
	Host        string  `json:"host"`
	Port        uint16  `json:"port"`
	Name        string  `json:"name"`
	User        string  `json:"user"`
	Password    *string `json:"password"`
	PasswordEnv *string `json:"password_env"`
	SSLMode     string  `json:"ssl_mode"`
}

func (d databaseSettings) connection(lookup func(string) (string, bool)) (*pgx.ConnConfig, error) {
	if dsn, ok := lookup("ASTRA_POSTGRES_DSN"); ok && dsn != "" {
		config, err := pgx.ParseConfig(dsn)
		if err != nil || config.Database == "" {
			return nil, errors.New("ASTRA_POSTGRES_DSN requires a valid PostgreSQL connection string and database name")
		}
		return config, nil
	}
	if d.User == "" || d.Name == "" || d.Port == 0 || d.Host == "" || strings.TrimSpace(d.Host) != d.Host {
		return nil, errors.New("configure database.host, port, name and user or provide ASTRA_POSTGRES_DSN")
	}
	host := d.Host
	if strings.HasPrefix(host, "[") || strings.HasSuffix(host, "]") {
		if !strings.HasPrefix(host, "[") || !strings.HasSuffix(host, "]") {
			return nil, errors.New("database.host requires a valid hostname or IP")
		}
		inner := host[1 : len(host)-1]
		ip, err := netip.ParseAddr(inner)
		if err != nil || !ip.Is6() {
			return nil, errors.New("database.host brackets require an IPv6 address")
		}
		host = inner
	}
	if strings.Contains(host, ":") {
		if _, err := netip.ParseAddr(host); err != nil {
			return nil, errors.New("database.host must be a hostname or IP without a port")
		}
	}
	mode := d.SSLMode
	if mode == "" {
		mode = "verify-full"
		ip, err := netip.ParseAddr(host)
		if strings.EqualFold(host, "localhost") || (err == nil && ip.IsLoopback()) {
			mode = "disable"
		}
	}
	switch mode {
	case "disable", "require", "verify-ca", "verify-full":
	default:
		return nil, errors.New("database.ssl_mode must be disable, require, verify-ca, or verify-full")
	}
	password, err := secretValue("database.password", d.Password, d.PasswordEnv, "", lookup)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{
		Scheme: "postgres", User: url.UserPassword(d.User, password), Host: net.JoinHostPort(host, strconv.Itoa(int(d.Port))),
		Path: "/" + d.Name, RawPath: "/" + url.PathEscape(d.Name),
		RawQuery: url.Values{"sslmode": {mode}}.Encode(),
	}
	config, err := pgx.ParseConfig(dsn.String())
	if err != nil {
		return nil, errors.New("database configuration does not form a valid PostgreSQL connection")
	}
	return config, nil
}

func (d databaseSettings) openStore(ctx context.Context) (*backend.Store, error) {
	cfg, err := d.connection(os.LookupEnv)
	if err != nil {
		return nil, err
	}
	return backend.OpenPostgreSQL(ctx, cfg.ConnString())
}
