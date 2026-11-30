//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

// pgx v5.12.0 applies libpq environment defaults even to explicit connection
// strings. The executable clears those inputs once, before opening any store.
func clearPostgreSQLEnvironment() error {
	for _, name := range []string{
		"PGHOST", "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD", "PGPASSFILE", "PGAPPNAME",
		"PGCONNECT_TIMEOUT", "PGSSLMODE", "PGSSLKEY", "PGSSLCERT", "PGSSLCERTMODE", "PGSSLSNI",
		"PGSSLROOTCERT", "PGSSLPASSWORD", "PGSSLNEGOTIATION", "PGTARGETSESSIONATTRS", "PGSERVICE",
		"PGSERVICEFILE", "PGTZ", "PGOPTIONS", "PGMINPROTOCOLVERSION", "PGMAXPROTOCOLVERSION",
		"PGCHANNELBINDING", "PGREQUIREAUTH",
	} {
		if err := os.Unsetenv(name); err != nil {
			return fmt.Errorf("clear inherited PostgreSQL setting %s: %w", name, err)
		}
	}
	return nil
}

type databaseSettings struct {
	DSN      *string               `json:"dsn"`
	Host     string                `json:"host"`
	Port     uint16                `json:"port"`
	Name     string                `json:"name"`
	User     string                `json:"user"`
	Password string                `json:"password"`
	SSLMode  string                `json:"ssl_mode"`
	Pool     *databasePoolSettings `json:"pool"`
}

type databasePoolSettings struct {
	MaxOpenConnections *int      `json:"max_open_connections"`
	MaxIdleConnections *int      `json:"max_idle_connections"`
	MaxIdleTime        *duration `json:"max_idle_time"`
	MaxLifetime        *duration `json:"max_lifetime"`
}

func (p *databasePoolSettings) effective() backend.DatabasePoolConfig {
	pool := backend.DefaultDatabasePoolConfig()
	if p == nil {
		return pool
	}
	if p.MaxOpenConnections != nil {
		pool.MaxOpenConnections = *p.MaxOpenConnections
		pool.MaxIdleConnections = min(pool.MaxIdleConnections, pool.MaxOpenConnections)
	}
	if p.MaxIdleConnections != nil {
		pool.MaxIdleConnections = *p.MaxIdleConnections
	}
	if p.MaxIdleTime != nil {
		pool.MaxIdleTime = time.Duration(*p.MaxIdleTime)
	}
	if p.MaxLifetime != nil {
		pool.MaxLifetime = time.Duration(*p.MaxLifetime)
	}
	return pool
}

func (d *databaseSettings) UnmarshalJSON(data []byte) error {
	type databaseFields databaseSettings
	fields := databaseFields(*d)
	if err := strictDecode(data, &fields); err != nil {
		return err
	}
	if fields.DSN != nil {
		var provided map[string]json.RawMessage
		if err := json.Unmarshal(data, &provided); err != nil {
			return err
		}
		allowed := 1
		if fields.Pool != nil {
			allowed++
		}
		if len(provided) != allowed || strings.TrimSpace(*fields.DSN) == "" {
			return errors.New("database.dsn requires a connection string and cannot be combined with individual connection fields")
		}
	}
	pool := fields.Pool.effective()
	if err := pool.Validate(); err != nil {
		return fmt.Errorf("database.pool: %w", err)
	}
	// Matchmaking can pin four mode locks and a shared gate while running SQL
	// on another pooled connection.
	if pool.MaxOpenConnections < 6 {
		return errors.New("database.pool.max_open_connections must be at least 6 for the host")
	}
	*d = databaseSettings(fields)
	return nil
}

func (d databaseSettings) connection() (*pgx.ConnConfig, error) {
	if d.DSN != nil {
		config, err := pgx.ParseConfig(explicitPostgreSQLDSN(*d.DSN))
		if err != nil || config.Database == "" {
			return nil, errors.New("database.dsn requires a valid PostgreSQL connection string and database name")
		}
		return config, nil
	}
	if d.User == "" || d.Name == "" || d.Port == 0 || d.Host == "" || strings.TrimSpace(d.Host) != d.Host {
		return nil, errors.New("configure database.host, port, name and user or provide database.dsn")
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
	query := url.Values{"sslmode": {mode}, "password": {d.Password}, "passfile": {""}, "sslcert": {""}, "sslkey": {""}, "sslrootcert": {""}}
	dsn := url.URL{
		Scheme: "postgres", User: url.User(d.User), Host: net.JoinHostPort(host, strconv.Itoa(int(d.Port))),
		Path: "/" + d.Name, RawPath: "/" + url.PathEscape(d.Name),
		// PostgreSQL URI options distinguish a literal plus sign from an encoded space.
		RawQuery: strings.ReplaceAll(query.Encode(), "+", "%20"),
	}
	config, err := pgx.ParseConfig(dsn.String())
	if err != nil {
		return nil, errors.New("database configuration does not form a valid PostgreSQL connection")
	}
	return config, nil
}

// Supply empty libpq file defaults before explicit options so the deployment
// can opt into named files without inheriting files from a user profile.
func explicitPostgreSQLDSN(dsn string) string {
	queryStart := 0
	switch {
	case strings.HasPrefix(dsn, "postgres://"):
		queryStart = len("postgres://")
	case strings.HasPrefix(dsn, "postgresql://"):
		queryStart = len("postgresql://")
	default:
		return "passfile='' servicefile='' sslcert='' sslkey='' sslrootcert='' " + dsn
	}
	// Find the query after userinfo. Keeping the raw URI structure preserves
	// pgx's support for comma-separated and bracketed IPv6 host lists.
	authority := dsn[queryStart:]
	if i := strings.IndexAny(authority, "@/"); i >= 0 && authority[i] == '@' {
		queryStart += i + 1
	}
	const defaults = "passfile=&servicefile=&sslcert=&sslkey=&sslrootcert="
	base, query, _ := strings.Cut(dsn[queryStart:], "?")
	if query != "" {
		query = "&" + query
	}
	return dsn[:queryStart] + base + "?" + defaults + query
}

func (d databaseSettings) openStore(ctx context.Context) (*backend.Store, error) {
	cfg, err := d.connection()
	if err != nil {
		return nil, err
	}
	return backend.OpenPostgreSQLWithPool(ctx, cfg.ConnString(), d.Pool.effective())
}
