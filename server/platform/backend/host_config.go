package backend

import (
	"context"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type HostConfigSource string

const (
	HostConfigEmbedded HostConfigSource = "embedded"
	HostConfigDefaults HostConfigSource = "defaults"
	HostConfigFile     HostConfigSource = "file"
)

func (s HostConfigSource) valid() bool {
	return s == "" || s == HostConfigEmbedded || s == HostConfigDefaults || s == HostConfigFile
}

// HostStartupConfig contains host-level settings safe for operators to read.
// The host never passes arbitrary configuration, files or secrets to this API.
type HostStartupConfig struct {
	Source                HostConfigSource
	FormatVersion         int
	HTTPBind              netip.AddrPort
	UDPBind               netip.AddrPort
	TLSEnabled            bool
	ReadHeaderTimeout     time.Duration
	ReadTimeout           time.Duration
	WriteTimeout          time.Duration
	IdleTimeout           time.Duration
	MaxHeaderBytes        int
	DrainTimeout          time.Duration
	RewardCommitTimeout   time.Duration
	EffectJournalCapacity int
	CPUProfiling          bool
	Release               *VerifiedRelease
}

type hostHTTPConfig struct {
	Address           string `json:"bind,omitempty"`
	TLS               bool   `json:"tls"`
	ReadHeaderTimeout string `json:"read_header_timeout"`
	ReadTimeout       string `json:"read_timeout"`
	WriteTimeout      string `json:"write_timeout"`
	IdleTimeout       string `json:"idle_timeout"`
	MaxHeaderBytes    int    `json:"max_header_bytes"`
}

type hostModeConfig struct {
	Key                           string              `json:"key"`
	Parent                        string              `json:"parent,omitempty"`
	SimulationHz                  uint32              `json:"simulation_hz"`
	MoveHz                        float64             `json:"move_hz"`
	SnapshotHz                    float64             `json:"snapshot_hz"`
	RecordIntervalTicks           uint32              `json:"record_interval_ticks"`
	RecordHz                      float64             `json:"record_hz"`
	RecordProjectionIntervalTicks uint32              `json:"record_projection_interval_ticks"`
	RecordProjectionHz            float64             `json:"record_projection_hz"`
	MaxPlayers                    int                 `json:"max_players"`
	MaxActors                     int                 `json:"max_actors"`
	ResumeTicks                   uint32              `json:"resume_ticks"`
	RewindTicks                   uint32              `json:"rewind_ticks"`
	MaxActionAgeTicks             uint32              `json:"max_action_age_ticks"`
	InputQueueSize                int                 `json:"input_queue_size"`
	InputsPerTick                 int                 `json:"inputs_per_tick"`
	Persistent                    bool                `json:"persistent"`
	Ranked                        bool                `json:"ranked"`
	Recording                     bool                `json:"recording"`
	NumericProperties             []string            `json:"numeric_properties,omitempty"`
	StringProperties              map[string][]string `json:"string_properties,omitempty"`
	MatchmakingWaitStages         []MatchWaitStage    `json:"matchmaking_wait_stages,omitempty"`
}

type hostFeatureConfig struct {
	Cluster           bool     `json:"cluster"`
	CertifiedUDP      bool     `json:"certified_udp"`
	PasswordRecovery  bool     `json:"password_recovery"`
	GuestAuth         bool     `json:"guest_auth"`
	EmailVerification bool     `json:"email_verification"`
	OperatorMFA       bool     `json:"operator_mfa"`
	PlatformEvents    bool     `json:"platform_events"`
	ScoreboardResets  bool     `json:"scoreboard_resets"`
	EffectJournal     bool     `json:"effect_journal"`
	CPUProfiling      bool     `json:"cpu_profiling"`
	MetricsScrape     bool     `json:"metrics_scrape_token_configured"`
	Providers         []string `json:"providers"`
}

type hostConfigView struct {
	Node                       roomdirectory.Node    `json:"node"`
	Source                     HostConfigSource      `json:"source"`
	FormatVersion              int                   `json:"format_version,omitempty"`
	HTTP                       hostHTTPConfig        `json:"http"`
	UDPBind                    string                `json:"udp_bind,omitempty"`
	Network                    *netcode.ServerLimits `json:"network,omitempty"`
	Placement                  HostPlacementConfig   `json:"placement"`
	Features                   hostFeatureConfig     `json:"features"`
	Release                    *VerifiedRelease      `json:"release,omitempty"`
	Modes                      []hostModeConfig      `json:"modes"`
	CharacterTemplates         []string              `json:"character_templates"`
	StorageIndexes             map[string][]string   `json:"storage_indexes"`
	DrainTimeout               string                `json:"drain_timeout"`
	RewardCommitTimeout        string                `json:"reward_commit_timeout"`
	EffectJournalCapacity      int                   `json:"effect_journal_capacity"`
	DatabaseMaxConnections     int                   `json:"database_max_connections"`
	DatabaseMaxIdleConnections int                   `json:"database_max_idle_connections"`
	DatabaseMaxIdleTime        string                `json:"database_max_idle_time"`
	DatabaseMaxLifetime        string                `json:"database_max_lifetime"`
}

func (a *API) hostConfig() hostConfigView {
	startup := a.hostStartup
	if startup.Source == "" {
		startup.Source = HostConfigEmbedded
	}
	view := hostConfigView{Node: a.rooms.node, Source: startup.Source, FormatVersion: startup.FormatVersion,
		Release: startup.Release,
		HTTP: hostHTTPConfig{TLS: startup.TLSEnabled, ReadHeaderTimeout: startup.ReadHeaderTimeout.String(),
			ReadTimeout: startup.ReadTimeout.String(), WriteTimeout: startup.WriteTimeout.String(),
			IdleTimeout: startup.IdleTimeout.String(), MaxHeaderBytes: startup.MaxHeaderBytes},
		Features: hostFeatureConfig{Cluster: a.rooms.directory != nil, CertifiedUDP: a.udpAuthority != nil,
			PasswordRecovery: a.resetSender != nil, GuestAuth: a.guestAuthEnabled, EmailVerification: a.emailVerificationSender != nil,
			OperatorMFA: a.operatorMFA != nil, PlatformEvents: a.events != nil,
			ScoreboardResets: a.scoreboardResets != nil, EffectJournal: a.effectStats != nil, CPUProfiling: a.cpuProfiler != nil,
			MetricsScrape: a.metricsKey.enabled,
			Providers:     slices.Sorted(maps.Keys(a.platforms))},
		CharacterTemplates: slices.Sorted(maps.Keys(a.templates)), StorageIndexes: make(map[string][]string),
		DrainTimeout: startup.DrainTimeout.String(), RewardCommitTimeout: startup.RewardCommitTimeout.String(),
		EffectJournalCapacity: startup.EffectJournalCapacity, DatabaseMaxConnections: a.store.db.Stats().MaxOpenConnections,
		DatabaseMaxIdleConnections: a.store.pool.MaxIdleConnections,
		DatabaseMaxIdleTime:        a.store.pool.MaxIdleTime.String(),
		DatabaseMaxLifetime:        a.store.pool.MaxLifetime.String(),
	}
	if startup.HTTPBind.IsValid() {
		view.HTTP.Address = startup.HTTPBind.String()
	}
	if a.rooms.network != nil {
		limits := a.rooms.network.Limits()
		view.Network = &limits
		if a.rooms.directory != nil {
			view.Placement = a.rooms.directory.placement.Placement
		}
	}
	if startup.UDPBind.IsValid() {
		view.UDPBind = startup.UDPBind.String()
	}
	for _, key := range slices.Sorted(maps.Keys(a.rooms.modes)) {
		mode := a.rooms.modes[key]
		config := mode.Options.Config
		view.Modes = append(view.Modes, hostModeConfig{Key: key, Parent: mode.Parent, SimulationHz: config.TicksPerSecond,
			MoveHz: reportRate(config.TicksPerSecond, config.MoveIntervalTicks), SnapshotHz: reportRate(config.TicksPerSecond, config.SnapshotIntervalTicks),
			RecordIntervalTicks: config.RecordIntervalTicks, RecordHz: reportRate(config.TicksPerSecond, config.RecordIntervalTicks),
			RecordProjectionIntervalTicks: config.RecordProjectionIntervalTicks,
			RecordProjectionHz:            reportRate(config.TicksPerSecond, config.EffectiveRecordProjectionIntervalTicks()),
			MaxPlayers:                    config.MaxPlayers, MaxActors: config.MaxActors, ResumeTicks: config.ResumeTicks, RewindTicks: config.RewindTicks,
			MaxActionAgeTicks: config.MaxActionAgeTicks, InputQueueSize: config.InputQueueSize, InputsPerTick: config.InputsPerTick,
			Persistent: mode.Persistent, Ranked: mode.Ranked, Recording: mode.Options.Record != nil || mode.Options.RecordDirectory != "",
			NumericProperties: slices.Clone(mode.NumericProperties), StringProperties: cloneMatchStringProperties(mode.StringProperties),
			MatchmakingWaitStages: mode.Matchmaking.WaitStages})
	}
	for key, collection := range a.collections {
		for _, index := range collection.Indexes {
			view.StorageIndexes[key] = append(view.StorageIndexes[key], index.Name)
		}
		slices.Sort(view.StorageIndexes[key])
	}
	return view
}

func reportRate(ticks, interval uint32) float64 {
	if interval == 0 {
		return 0
	}
	return float64(ticks) / float64(interval)
}

func (a *API) hostNodes(ctx context.Context) ([]roomdirectory.Node, error) {
	if a.rooms.directory == nil {
		return []roomdirectory.Node{a.rooms.node}, nil
	}
	return a.rooms.directory.projection().Hosts(ctx)
}

func (a *API) registerHostConfig() {
	a.operator("GET /v1/admin/host/config", "hosts.config", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		if forwarded, err := a.routeHost(w, r, r.URL.Query().Get("node")); forwarded || err != nil {
			return err
		}
		return Respond(w, a.hostConfig(), nil)
	})
	a.operator("GET /v1/admin/host/config/nodes", "hosts.config", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		nodes, err := a.hostNodes(r.Context())
		return Respond(w, nodes, err)
	})
}
