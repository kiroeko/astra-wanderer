//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/catalog"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type duration time.Duration

func (d duration) String() string { return time.Duration(d).String() }

func (d *duration) Set(s string) error {
	value, err := time.ParseDuration(s)
	if err == nil {
		*d = duration(value)
	}
	return err
}

func (d *duration) UnmarshalText(data []byte) error { return d.Set(string(data)) }

type hostSettings struct {
	HTTP                    string                      `json:"http"`
	UDP                     string                      `json:"udp"`
	PublicAPI               string                      `json:"public_api"`
	PublicUDP               string                      `json:"public_udp"`
	TrustedProxyCIDRs       []netip.Prefix              `json:"trusted_proxy_cidrs"`
	AdminOrigin             string                      `json:"admin_origin"`
	Node                    string                      `json:"node"`
	Role                    roomdirectory.NodeRole      `json:"role"`
	Cluster                 bool                        `json:"cluster"`
	Release                 string                      `json:"release"`
	ReleaseArtifacts        *releaseArtifacts           `json:"release_artifacts"`
	Placement               backend.HostPlacementConfig `json:"placement"`
	ClusterKey              string                      `json:"cluster_key"`
	OperatorMFAKey          string                      `json:"operator_mfa_key"`
	CPUProfiling            bool                        `json:"cpu_profiling"`
	DirectIP                bool                        `json:"direct_ip"`
	UDPCA                   string                      `json:"udp_ca"`
	ExplorationConfig       string                      `json:"exploration_config"`
	RecordDirectory         string                      `json:"record_directory"`
	CombatTraceFile         string                      `json:"combat_trace_file"`
	EffectJournalDirectory  string                      `json:"effect_journal_directory"`
	EffectJournalMaxPending int                         `json:"effect_journal_max_pending"`
	DLL                     string                      `json:"dll"`
	TLSCert                 string                      `json:"tls_cert"`
	TLSKey                  string                      `json:"tls_key"`
	Drain                   duration                    `json:"drain"`
	RewardCommitTimeout     duration                    `json:"reward_commit_timeout"`
}

type networkSettings struct {
	PollInterval       duration                   `json:"poll_interval"`
	JoinTimeout        duration                   `json:"join_timeout"`
	MaxRooms           int                        `json:"max_rooms"`
	MaxConnections     int                        `json:"max_connections"`
	MaxMessagesPerPoll int                        `json:"max_messages_per_poll"`
	ReceiveQuota       netcode.ReceiveQuotaConfig `json:"receive_quota"`
	SendBudget         netcode.SendBudgetConfig   `json:"send_budget"`
	SplitReliableLanes bool                       `json:"split_reliable_lanes"`
}

type metricsSettings struct {
	ScrapeToken string `json:"scrape_token"`
}

type accountSettings struct {
	PublicRegistration  bool `json:"public_registration"`
	SelfServiceDeletion bool `json:"self_service_deletion"`
}

func (h hostSettings) effectJournalPath() string {
	// Hex preserves case-sensitive node identities on Windows filesystems.
	return filepath.Join(h.EffectJournalDirectory, fmt.Sprintf("node-%x.db", h.Node))
}

type serveSettings struct {
	source                         string
	catalog                        *catalog.Catalog
	roomFingerprints               map[string]string
	Version                        int                                 `json:"format_version"`
	Administrators                 []backend.AdministratorDefinition   `json:"administrators"`
	Accounts                       accountSettings                     `json:"accounts"`
	Database                       databaseSettings                    `json:"database"`
	Redis                          redisSettings                       `json:"redis"`
	Gameplay                       catalog.Settings                    `json:"gameplay"`
	SMTP                           smtpSettings                        `json:"smtp"`
	Steam                          steamSettings                       `json:"steam"`
	Host                           hostSettings                        `json:"host"`
	Network                        networkSettings                     `json:"network"`
	Metrics                        metricsSettings                     `json:"metrics"`
	RoomDefaults                   catalog.RoomSettings                `json:"room_defaults"`
	Modes                          map[string]json.RawMessage          `json:"modes"`
	MatchmakingProperties          map[string][]string                 `json:"matchmaking_properties"`
	MatchmakingStringProperties    map[string]map[string][]string      `json:"matchmaking_string_properties"`
	MatchmakingConfirmationSeconds map[string]int                      `json:"matchmaking_confirmation_seconds"`
	MatchmakingWaitStages          map[string][]backend.MatchWaitStage `json:"matchmaking_wait_stages"`
	StorageIndexes                 map[string][]backend.StorageIndex   `json:"storage_indexes"`
}

func defaultServeSettings() serveSettings {
	n := netcode.DefaultServerConfig(nil)
	return serveSettings{
		Version:  1,
		Database: databaseSettings{Host: "127.0.0.1", Port: 5432},
		Redis:    redisSettings{Channel: "astra:live:v1"},
		Host: hostSettings{HTTP: "127.0.0.1:7080", UDP: "127.0.0.1:7000", Node: "local", Role: roomdirectory.NodeCombined, TrustedProxyCIDRs: []netip.Prefix{}, Drain: duration(3 * time.Second), RewardCommitTimeout: duration(backend.DefaultRewardCommitTimeout),
			EffectJournalDirectory: "state/effects", EffectJournalMaxPending: 8192},
		Network: networkSettings{
			PollInterval: duration(n.PollInterval), JoinTimeout: duration(n.JoinTimeout),
			MaxRooms: n.MaxRooms, MaxConnections: n.MaxConnections, MaxMessagesPerPoll: n.MaxMessagesPerPoll, ReceiveQuota: n.ReceiveQuota,
			SendBudget: netcode.DefaultSendBudgetConfig(), SplitReliableLanes: true,
		},
		RoomDefaults: catalog.RoomSettings(netcode.DefaultRoomConfig()),
		StorageIndexes: map[string][]backend.StorageIndex{
			"preferences": {{Name: "volume", Path: "audio.volume", Kind: "number"}},
			"profile":     {{Name: "title", Path: "title", Kind: "string"}},
		},
	}
}

func (n networkSettings) config() netcode.ServerConfig {
	if n.SplitReliableLanes && n.SendBudget == (netcode.SendBudgetConfig{}) {
		n.SendBudget = netcode.DefaultSendBudgetConfig()
	}
	return netcode.ServerConfig{
		PollInterval: time.Duration(n.PollInterval), JoinTimeout: time.Duration(n.JoinTimeout), MaxRooms: n.MaxRooms,
		MaxConnections: n.MaxConnections, MaxMessagesPerPoll: n.MaxMessagesPerPoll, ReceiveQuota: n.ReceiveQuota, RequireReservations: true,
		SendBudget: n.SendBudget, SplitReliableLanes: n.SplitReliableLanes,
	}
}

func bindServeFlags(h *hostSettings) (*flag.FlagSet, *string) {
	f := flag.NewFlagSet("serve", flag.ContinueOnError)
	path := configPathFlag(f)
	f.StringVar(&h.HTTP, "http", h.HTTP, "HTTP bind address")
	f.StringVar(&h.UDP, "udp", h.UDP, "UDP bind address")
	f.StringVar(&h.PublicAPI, "public-api", h.PublicAPI, "HTTP origin advertised to clients")
	f.StringVar(&h.PublicUDP, "public-udp", h.PublicUDP, "UDP endpoint advertised to clients")
	f.StringVar(&h.AdminOrigin, "admin-origin", h.AdminOrigin, "trusted browser origin for the separate operator app")
	f.StringVar(&h.Node, "node", h.Node, "cluster node identifier")
	f.StringVar((*string)(&h.Role), "role", string(h.Role), "node role: combined, matchmaker or room")
	f.BoolVar(&h.Cluster, "cluster", h.Cluster, "enable the shared PostgreSQL room directory")
	f.BoolVar(&h.DirectIP, "direct-ip", h.DirectIP, "allow encrypted direct-IP UDP on a trusted LAN")
	f.StringVar(&h.UDPCA, "udp-ca", h.UDPCA, "Ed25519 authority key for authenticated UDP")
	f.StringVar(&h.ExplorationConfig, "exploration-config", h.ExplorationConfig, "path to a version 1 exploration map catalog")
	f.StringVar(&h.DLL, "dll", h.DLL, "path to the Astra native library")
	f.StringVar(&h.TLSCert, "tls-cert", h.TLSCert, "HTTP TLS certificate file")
	f.StringVar(&h.TLSKey, "tls-key", h.TLSKey, "HTTP TLS key file")
	f.Var(&h.Drain, "drain", "time for existing rooms to run during shutdown")
	f.Var(&h.RewardCommitTimeout, "reward-commit-timeout", "deadline for persisting rewards before publishing the tick")
	return f, path
}

func loadServeSettings(args []string) (serveSettings, error) {
	c := defaultServeSettings()
	cli := c.Host
	flags, path := bindServeFlags(&cli)
	if err := flags.Parse(args); err != nil {
		return c, err
	}
	if flags.NArg() != 0 {
		return c, errors.New("unexpected positional argument for serve")
	}
	c, err := loadConfigFile(*path)
	if err != nil {
		return c, err
	}
	// Reapply only explicitly supplied flags to the loaded values, including false and zero.
	overrides, _ := bindServeFlags(&c.Host)
	var overrideErr error
	flags.Visit(func(f *flag.Flag) {
		if overrideErr == nil {
			overrideErr = overrides.Set(f.Name, f.Value.String())
		}
	})
	if overrideErr != nil {
		return c, overrideErr
	}
	if !c.Host.Role.Valid() {
		return c, errors.New("host.role must be combined, matchmaker or room")
	}
	if c.Host.Role != roomdirectory.NodeCombined && !c.Host.Cluster {
		return c, errors.New("host.role matchmaker or room requires host.cluster")
	}
	if c.Host.CombatTraceFile != "" && !c.Host.Role.AllowsRooms() {
		return c, errors.New("host.combat_trace_file requires a room host")
	}
	if c.Gameplay.ArenaRecovery && !c.Host.Cluster {
		return c, errors.New("gameplay.arena_recovery requires host.cluster")
	}
	if c.Gameplay.ExpeditionRecovery && !c.Host.Cluster {
		return c, errors.New("gameplay.expedition_recovery requires host.cluster")
	}
	if c.Host.RewardCommitTimeout <= 0 {
		return c, errors.New("host.reward_commit_timeout must be positive")
	}
	if c.Host.EffectJournalDirectory == "" || c.Host.EffectJournalMaxPending <= 0 {
		return c, errors.New("host requires an effect_journal_directory and a positive effect_journal_max_pending")
	}
	if err := c.Network.config().Validate(); err != nil {
		return c, fmt.Errorf("network: %w", err)
	}
	if !backend.ValidMetricsScrapeToken(c.Metrics.ScrapeToken) {
		return c, errors.New("metrics.scrape_token must be empty or contain 32 to 256 visible ASCII characters without spaces")
	}
	if err := c.Host.Placement.Validate(); err != nil {
		return c, fmt.Errorf("host.placement: %w", err)
	}
	if c.Host.Release != "" && !backend.ValidKey(c.Host.Release, 96) {
		return c, errors.New("host.release must be a key of up to 96 characters")
	}
	if err := netcode.RoomConfig(c.RoomDefaults).Validate(); err != nil {
		return c, fmt.Errorf("room_defaults: %w", err)
	}
	c.catalog, err = catalog.Load(c.Gameplay, c.Host.ExplorationConfig, c.RoomDefaults, c.Modes,
		c.MatchmakingProperties, c.MatchmakingStringProperties, c.MatchmakingConfirmationSeconds, c.MatchmakingWaitStages)
	if err != nil {
		return c, err
	}
	release, err := c.Host.releaseContract()
	if err != nil {
		return c, err
	}
	c.roomFingerprints, err = c.catalog.RealtimeFingerprints(release)
	if err != nil {
		return c, fmt.Errorf("fingerprint realtime room families: %w", err)
	}
	for key, indexes := range c.StorageIndexes {
		if key != "preferences" && key != "profile" && key != "progress" {
			return c, fmt.Errorf("storage_indexes: unknown collection %q", key)
		}
		if err := backend.ValidateStorageIndexes(indexes); err != nil {
			return c, fmt.Errorf("storage_indexes.%s: %w", key, err)
		}
	}
	return c, nil
}

func configPathFlag(f *flag.FlagSet) *string {
	return f.String("config", "", "path to a version 1 server JSON configuration")
}

func loadConfigFile(path string) (serveSettings, error) {
	c := defaultServeSettings()
	if path == "" {
		executable, err := os.Executable()
		if err != nil {
			return c, err
		}
		for _, dir := range []string{"configs", filepath.Join(filepath.Dir(executable), "configs"), filepath.Join("server", "configs")} {
			candidate := filepath.Join(dir, "config.local.json")
			if _, err := os.Stat(candidate); err == nil {
				path = candidate
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				return c, err
			}
		}
	}
	if path != "" {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return c, err
		}
		c.source = absolute
		c.Version = 0
		data, err := os.ReadFile(path)
		if err != nil {
			return c, err
		}
		if err := checkJSONDocument(data); err != nil {
			return c, fmt.Errorf("config %s: %w", path, err)
		}
		if err := strictDecode(data, &c); err != nil {
			return c, fmt.Errorf("config %s: %w", path, err)
		}
		if c.Version != 1 {
			return c, errors.New("config requires format_version 1")
		}
		for _, field := range []*string{&c.Host.UDPCA, &c.Host.ExplorationConfig, &c.Host.DLL, &c.Host.TLSCert, &c.Host.TLSKey, &c.Host.RecordDirectory, &c.Host.CombatTraceFile, &c.Host.EffectJournalDirectory} {
			if *field != "" && !filepath.IsAbs(*field) {
				*field = filepath.Join(filepath.Dir(absolute), *field)
			}
		}
	}
	return c, nil
}

func strictDecode(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

func checkJSONDocument(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := checkJSONValue(d); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("expected a single JSON document")
	}
	return nil
}

func checkJSONValue(d *json.Decoder) error {
	token, err := d.Token()
	if err != nil {
		return err
	}
	if token == nil {
		return errors.New("null is not a configuration value")
	}
	delim, composite := token.(json.Delim)
	if !composite {
		return nil
	}
	keys := map[string]bool{}
	for d.More() {
		if delim == '{' {
			keyToken, err := d.Token()
			if err != nil {
				return err
			}
			key := keyToken.(string)
			if keys[key] {
				return fmt.Errorf("duplicate configuration key %q", key)
			}
			keys[key] = true
		}
		if err := checkJSONValue(d); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}
