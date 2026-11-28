//go:build windows && amd64

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/kiroeko/astra-wanderer/server/backend"
	"github.com/kiroeko/astra-wanderer/server/gameplay/exploration"
	"github.com/kiroeko/astra-wanderer/server/native"
	"github.com/kiroeko/astra-wanderer/server/netcode"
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
	HTTP                    string   `json:"http"`
	UDP                     string   `json:"udp"`
	PublicAPI               string   `json:"public_api"`
	PublicUDP               string   `json:"public_udp"`
	AdminOrigin             string   `json:"admin_origin"`
	Node                    string   `json:"node"`
	Cluster                 bool     `json:"cluster"`
	ClusterKey              *string  `json:"cluster_key"`
	ClusterKeyEnv           *string  `json:"cluster_key_env"`
	DirectIP                bool     `json:"direct_ip"`
	UDPCA                   string   `json:"udp_ca"`
	ExplorationConfig       string   `json:"exploration_config"`
	RecordDirectory         string   `json:"record_directory"`
	EffectJournalDirectory  string   `json:"effect_journal_directory"`
	EffectJournalMaxPending int      `json:"effect_journal_max_pending"`
	DLL                     string   `json:"dll"`
	TLSCert                 string   `json:"tls_cert"`
	TLSKey                  string   `json:"tls_key"`
	Drain                   duration `json:"drain"`
	RewardCommitTimeout     duration `json:"reward_commit_timeout"`
}

type networkSettings struct {
	PollInterval       duration `json:"poll_interval"`
	JoinTimeout        duration `json:"join_timeout"`
	MaxRooms           int      `json:"max_rooms"`
	MaxConnections     int      `json:"max_connections"`
	MaxMessagesPerPoll int      `json:"max_messages_per_poll"`
}

func (h hostSettings) effectJournalPath() string {
	// Hex preserves case-sensitive node identities on Windows filesystems.
	return filepath.Join(h.EffectJournalDirectory, fmt.Sprintf("node-%x.db", h.Node))
}

// Keep the public configuration names independent of the replay's Go field names.
// Conversion to netcode.RoomConfig checks completeness at compile time.
type roomSettings struct {
	TicksPerSecond            uint32 `json:"ticks_per_second"`
	MoveIntervalTicks         uint32 `json:"move_interval_ticks"`
	SnapshotIntervalTicks     uint32 `json:"snapshot_interval_ticks"`
	MoveTimeoutTicks          uint32 `json:"move_timeout_ticks"`
	ResumeTicks               uint32 `json:"resume_ticks"`
	RewindTicks               uint32 `json:"rewind_ticks"`
	MaxActionAgeTicks         uint32 `json:"max_action_age_ticks"`
	MaxActionLeadTicks        uint32 `json:"max_action_lead_ticks"`
	MaxPlayers                int    `json:"max_players"`
	MaxActors                 int    `json:"max_actors"`
	MaxEventsPerTick          int    `json:"max_events_per_tick"`
	InboxSize                 int    `json:"inbox_size"`
	PeerInboxSize             int    `json:"peer_inbox_size"`
	ReliableQueueSize         int    `json:"reliable_queue_size"`
	ResultHistorySize         int    `json:"result_history_size"`
	InputQueueSize            int    `json:"input_queue_size"`
	InputsPerTick             int    `json:"inputs_per_tick"`
	MaxViewExtrapolationTicks uint32 `json:"max_view_extrapolation_ticks"`
}

type serveSettings struct {
	source                string
	Version               int                               `json:"format_version"`
	Database              databaseSettings                  `json:"database"`
	Gameplay              gameplaySettings                  `json:"gameplay"`
	SMTP                  smtpSettings                      `json:"smtp"`
	Steam                 steamSettings                     `json:"steam"`
	Host                  hostSettings                      `json:"host"`
	Network               networkSettings                   `json:"network"`
	RoomDefaults          roomSettings                      `json:"room_defaults"`
	Modes                 map[string]json.RawMessage        `json:"modes"`
	MatchmakingProperties map[string][]string               `json:"matchmaking_properties"`
	StorageIndexes        map[string][]backend.StorageIndex `json:"storage_indexes"`
}

func defaultServeSettings() serveSettings {
	n := netcode.DefaultServerConfig(nil)
	return serveSettings{
		Version:  1,
		Database: databaseSettings{Host: "127.0.0.1", Port: 3306},
		Host: hostSettings{HTTP: "127.0.0.1:7080", UDP: "127.0.0.1:7000", Node: "local", Drain: duration(3 * time.Second), RewardCommitTimeout: duration(backend.DefaultRewardCommitTimeout),
			EffectJournalDirectory: "state/effects", EffectJournalMaxPending: 8192},
		Network:      networkSettings{duration(n.PollInterval), duration(n.JoinTimeout), n.MaxRooms, n.MaxConnections, n.MaxMessagesPerPoll},
		RoomDefaults: roomSettings(netcode.DefaultRoomConfig()),
		StorageIndexes: map[string][]backend.StorageIndex{
			"preferences": {{Name: "volume", Path: "audio.volume", Kind: "number"}},
			"profile":     {{Name: "title", Path: "title", Kind: "string"}},
		},
	}
}

func (n networkSettings) config() netcode.ServerConfig {
	return netcode.ServerConfig{
		PollInterval: time.Duration(n.PollInterval), JoinTimeout: time.Duration(n.JoinTimeout), MaxRooms: n.MaxRooms,
		MaxConnections: n.MaxConnections, MaxMessagesPerPoll: n.MaxMessagesPerPoll, RequireReservations: true,
	}
}

func bindServeFlags(h *hostSettings) (*flag.FlagSet, *string, *string) {
	f := flag.NewFlagSet("serve", flag.ContinueOnError)
	path := configPathFlag(f)
	legacyLobby := f.String("cluster-lobby", "", "legacy flag for enabling the shared MySQL room directory")
	f.StringVar(&h.HTTP, "http", h.HTTP, "HTTP bind address")
	f.StringVar(&h.UDP, "udp", h.UDP, "UDP bind address")
	f.StringVar(&h.PublicAPI, "public-api", h.PublicAPI, "HTTP origin advertised to clients")
	f.StringVar(&h.PublicUDP, "public-udp", h.PublicUDP, "UDP endpoint advertised to clients")
	f.StringVar(&h.AdminOrigin, "admin-origin", h.AdminOrigin, "trusted browser origin for the separate operator app")
	f.StringVar(&h.Node, "node", h.Node, "room host identifier")
	f.BoolVar(&h.Cluster, "cluster", h.Cluster, "enable the shared MySQL room directory")
	f.BoolVar(&h.DirectIP, "direct-ip", h.DirectIP, "allow encrypted direct-IP UDP on a trusted LAN")
	f.StringVar(&h.UDPCA, "udp-ca", h.UDPCA, "Ed25519 authority key for authenticated UDP")
	f.StringVar(&h.ExplorationConfig, "exploration-config", h.ExplorationConfig, "path to a version 1 exploration map catalog")
	f.StringVar(&h.DLL, "dll", h.DLL, "path to astra_native.dll")
	f.StringVar(&h.TLSCert, "tls-cert", h.TLSCert, "HTTP TLS certificate file")
	f.StringVar(&h.TLSKey, "tls-key", h.TLSKey, "HTTP TLS key file")
	f.Var(&h.Drain, "drain", "time for existing rooms to run during shutdown")
	f.Var(&h.RewardCommitTimeout, "reward-commit-timeout", "deadline for persisting rewards before publishing the tick")
	return f, path, legacyLobby
}

func loadServeSettings(args []string) (serveSettings, error) {
	c := defaultServeSettings()
	cli := c.Host
	flags, path, legacyLobby := bindServeFlags(&cli)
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
	overrides, _, _ := bindServeFlags(&c.Host)
	var overrideErr error
	flags.Visit(func(f *flag.Flag) {
		if overrideErr == nil {
			overrideErr = overrides.Set(f.Name, f.Value.String())
		}
	})
	if overrideErr != nil {
		return c, overrideErr
	}
	if *legacyLobby != "" {
		c.Host.Cluster = true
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
	if err := netcode.RoomConfig(c.RoomDefaults).Validate(); err != nil {
		return c, fmt.Errorf("room_defaults: %w", err)
	}
	if _, err := c.Gameplay.templates(); err != nil {
		return c, err
	}
	if err := c.Gameplay.victory().Validate(); err != nil {
		return c, errors.New("gameplay.arena_victory requires a valid gold or item award")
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
	return f.String("config", os.Getenv("ASTRA_CONFIG"), "path to a version 1 server JSON configuration")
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
		for _, field := range []*string{&c.Host.UDPCA, &c.Host.ExplorationConfig, &c.Host.DLL, &c.Host.TLSCert, &c.Host.TLSKey, &c.Host.RecordDirectory, &c.Host.EffectJournalDirectory} {
			if *field != "" && !filepath.IsAbs(*field) {
				*field = filepath.Join(filepath.Dir(absolute), *field)
			}
		}
	}
	for _, pair := range []struct {
		name       string
		value, env *string
	}{
		{"database.password", c.Database.Password, c.Database.PasswordEnv},
		{"host.cluster_key", c.Host.ClusterKey, c.Host.ClusterKeyEnv},
		{"smtp.password", c.SMTP.Password, c.SMTP.PasswordEnv},
		{"steam.web_key", c.Steam.WebKey, c.Steam.WebKeyEnv},
	} {
		if err := validateSecret(pair.name, pair.value, pair.env); err != nil {
			return c, err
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

func (c serveSettings) modeConfigs(layouts []exploration.Layout) (map[string]netcode.RoomConfig, error) {
	type bounds struct{ capacity, npcs int }
	modes := map[string]bounds{"arena": {native.ArenaPlayerCapacity, 1}, "farm": {64, 0}}
	for _, layout := range layouts {
		if _, exists := modes[layout.Key]; exists {
			return nil, fmt.Errorf("duplicate or reserved mode %q", layout.Key)
		}
		modes[layout.Key] = bounds{layout.Capacity, len(layout.Guards)}
	}
	for key := range c.Modes {
		if _, ok := modes[key]; !ok {
			return nil, fmt.Errorf("modes: unknown mode %q", key)
		}
	}
	for key := range c.MatchmakingProperties {
		if _, ok := modes[key]; !ok {
			return nil, fmt.Errorf("matchmaking_properties: unknown mode %q", key)
		}
	}
	result := make(map[string]netcode.RoomConfig, len(modes))
	for key, limit := range modes {
		cfg := c.RoomDefaults
		cfg.MaxPlayers = min(cfg.MaxPlayers, limit.capacity)
		if raw, ok := c.Modes[key]; ok {
			if err := strictDecode(raw, &cfg); err != nil {
				return nil, fmt.Errorf("mode %s: %w", key, err)
			}
		}
		if cfg.MaxPlayers > limit.capacity || cfg.MaxActors < cfg.MaxPlayers+limit.npcs {
			return nil, fmt.Errorf("mode %s: player capacity is %d; max_actors must cover players and %d NPCs", key, limit.capacity, limit.npcs)
		}
		room := netcode.RoomConfig(cfg)
		if err := room.Validate(); err != nil {
			return nil, fmt.Errorf("mode %s: %w", key, err)
		}
		result[key] = room
	}
	return c.Gameplay.selectModes(result, layouts)
}
