//go:build windows && amd64

package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

type databaseSettings struct {
	Host        string  `json:"host"`
	Port        uint16  `json:"port"`
	Name        string  `json:"name"`
	User        string  `json:"user"`
	Password    *string `json:"password"`
	PasswordEnv *string `json:"password_env"`
}

func (d databaseSettings) connection(lookup func(string) (string, bool)) (*mysql.Config, error) {
	if dsn, ok := lookup("ASTRA_MYSQL_DSN"); ok && dsn != "" {
		config, err := mysql.ParseDSN(dsn)
		if err != nil || config.DBName == "" {
			return nil, errors.New("ASTRA_MYSQL_DSN requires a valid MySQL DSN and database name")
		}
		return config, nil
	}
	if d.User == "" || d.Name == "" || d.Port == 0 || d.Host == "" || strings.TrimSpace(d.Host) != d.Host {
		return nil, errors.New("configure database.host, port, name and user or provide ASTRA_MYSQL_DSN")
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
	c := mysql.NewConfig()
	c.Net, c.Addr, c.DBName, c.User = "tcp", net.JoinHostPort(host, strconv.Itoa(int(d.Port))), d.Name, d.User
	password, err := secretValue("database.password", d.Password, d.PasswordEnv, "", lookup)
	if err != nil {
		return nil, err
	}
	c.Passwd = password
	return c, nil
}

func (d databaseSettings) openStore(ctx context.Context) (*backend.Store, error) {
	cfg, err := d.connection(os.LookupEnv)
	if err != nil {
		return nil, err
	}
	return backend.OpenMySQL(ctx, cfg)
}
