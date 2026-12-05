package backend

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
	"github.com/kiroeko/astra-wanderer/server/platform/application/playeraccounts"
	"github.com/kiroeko/astra-wanderer/server/platform/core/hoststats"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

type CharacterTemplate = characters.Template

type APIOptions struct {
	AdminOrigin              string
	TrustedProxyCIDRs        []netip.Prefix
	Logger                   *slog.Logger
	Templates                []CharacterTemplate
	InitializePlayer         playeraccounts.Initialize
	UpdatePlayerDisplayName  PlayerDisplayNameUpdater
	DisableAccountSaveSlots  bool
	DisableCharacterCreation bool
	DisableGuestAccounts     bool
	DisableRegistration      bool
	DisableSelfDeletion      bool
	DisablePlayerBlocking    bool
	Friends                  PlayerFriendPolicy
	GameDeviceTakeover       bool
	// RebindGameDeviceTx updates game-owned continuations during a device replacement.
	RebindGameDeviceTx  func(ctx context.Context, tx *sql.Tx, account, previous, next string) error
	Rewards             *RewardQueue
	EffectStats         func() outbox.Stats
	PasswordReset       PasswordResetSender
	GuestAuthEnabled    bool
	VerifyEmail         EmailVerificationSender
	ExportGameData      AccountExportGameData
	ImportGameData      AccountImportGameData
	PurgeGameData       AccountPurgeGameData
	AssetEvidence       assets.ReconciliationEvidence
	UDPAuthority        *UDPAuthority
	OperatorMFA         *OperatorMFA
	Collections         []StorageCollection
	Platforms           []PlatformConfig
	Events              *PlatformEvents
	Operations          []Operation
	OperationHooks      []OperationHook
	ScoreboardResets    *scoreboards.ResetDispatcher
	TournamentLifecycle *TournamentLifecycleDispatcher
	HostStartup         HostStartupConfig
	MetricsScrapeToken  string
	ApplicationMetrics  *ApplicationMetrics
	LiveBus             LiveWakeBus

	// Games with per-visit approval can omit the durable grant and party-share routes.
	DisablePersistentWorldGrants bool
	WorldVisitApproved           func(context.Context, *sql.Tx, string, string, string) error
}

type API struct {
	store                     *Store
	friends                   PlayerFriendPolicy
	rooms                     *Rooms
	mux                       *http.ServeMux
	origin                    string
	trustedProxyCIDRs         []netip.Prefix
	logger                    *slog.Logger
	templates                 map[string]CharacterTemplate
	initializePlayer          playeraccounts.Initialize
	updatePlayerDisplayName   PlayerDisplayNameUpdater
	disableAccountSaveSlots   bool
	disableCharacterCreation  bool
	collections               map[string]StorageCollection
	platforms                 map[string]PlatformConfig
	login                     authLimiter
	matcher                   *Matchmaker
	rewards                   *RewardQueue
	effectStats               func() outbox.Stats
	resetSender               PasswordResetSender
	resetRequests             chan string
	guestAuthEnabled          bool
	emailVerificationSender   EmailVerificationSender
	emailVerificationRequests chan emailVerificationRequest
	exportGameData            AccountExportGameData
	importGameData            AccountImportGameData
	deletions                 *deletion.Service
	assetEvidence             assets.ReconciliationEvidence
	accountExports            chan struct{}
	accountImports            chan struct{}
	udpAuthority              *UDPAuthority
	operatorMFA               *OperatorMFA
	live                      *liveHub
	liveBus                   LiveWakeBus
	realtimeHTTP              realtimeHTTPRegistry
	events                    *PlatformEvents
	operations                operationRegistry
	scoreboardResets          *scoreboards.ResetDispatcher
	tournamentLifecycle       *TournamentLifecycleDispatcher
	hostStartup               HostStartupConfig
	hostResources             *hoststats.Sampler
	cpuProfiler               *hoststats.CPUProfiler
	metricsKey                metricsScrapeKey
	httpMetrics               apiHTTPMetrics
	applicationMetrics        *ApplicationMetrics
	worldVisitApproved        func(context.Context, *sql.Tx, string, string, string) error
	rebindGameDeviceTx        func(context.Context, *sql.Tx, string, string, string) error
	overviewCounts            dashboardCountCache
}

type httpEndpoint func(http.ResponseWriter, *http.Request) error

// PlayerHandler handles a game-authenticated request.
type PlayerHandler = func(http.ResponseWriter, *http.Request, Identity) error

type accountEndpoint = PlayerHandler

func NewAPI(store *Store, rooms *Rooms, options APIOptions) (*API, error) {
	if store == nil || rooms == nil || len(options.Templates) == 0 || !options.HostStartup.Source.valid() || !ValidMetricsScrapeToken(options.MetricsScrapeToken) {
		return nil, ErrInvalid
	}
	if rooms.node.Role != "" && rooms.node.Role != roomdirectory.NodeCombined && rooms.directory == nil {
		return nil, ErrInvalid
	}
	if options.ScoreboardResets != nil && !options.ScoreboardResets.Uses(store.Scoreboards) {
		return nil, ErrInvalid
	}
	if options.TournamentLifecycle != nil && options.TournamentLifecycle.store != store {
		return nil, ErrInvalid
	}
	if (rooms.node.UDPIdentity != "") != (options.UDPAuthority != nil) {
		return nil, ErrInvalid
	}
	if options.AdminOrigin != "" && !validOrigin(options.AdminOrigin) {
		return nil, ErrInvalid
	}
	for _, prefix := range options.TrustedProxyCIDRs {
		if !prefix.IsValid() || prefix.Addr().Is4In6() {
			return nil, ErrInvalid
		}
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	matcher, err := NewMatchmaker(store.db, rooms, store.matchCharacters, store.matchQueueSettings, options.Logger)
	if err != nil {
		return nil, err
	}
	matcher.bindPartyDeviceSessions = options.GameDeviceTakeover
	api := &API{
		store: store, rooms: rooms, mux: http.NewServeMux(), logger: options.Logger,
		friends:                  options.Friends,
		worldVisitApproved:       options.WorldVisitApproved,
		rebindGameDeviceTx:       options.RebindGameDeviceTx,
		metricsKey:               newMetricsScrapeKey(options.MetricsScrapeToken),
		applicationMetrics:       options.ApplicationMetrics,
		initializePlayer:         options.InitializePlayer,
		updatePlayerDisplayName:  options.UpdatePlayerDisplayName,
		disableAccountSaveSlots:  options.DisableAccountSaveSlots,
		disableCharacterCreation: options.DisableCharacterCreation,
		origin:                   options.AdminOrigin, templates: make(map[string]CharacterTemplate, len(options.Templates)),
		trustedProxyCIDRs:       slices.Clone(options.TrustedProxyCIDRs),
		matcher:                 matcher,
		rewards:                 options.Rewards,
		effectStats:             options.EffectStats,
		resetSender:             options.PasswordReset,
		guestAuthEnabled:        options.GuestAuthEnabled,
		emailVerificationSender: options.VerifyEmail,
		exportGameData:          options.ExportGameData,
		importGameData:          options.ImportGameData,
		assetEvidence:           options.AssetEvidence,
		accountExports:          make(chan struct{}, 2),
		accountImports:          make(chan struct{}, 2),
		udpAuthority:            options.UDPAuthority,
		operatorMFA:             options.OperatorMFA,
		live:                    newLiveHub(),
		liveBus:                 options.LiveBus,
		events:                  options.Events, scoreboardResets: options.ScoreboardResets,
		tournamentLifecycle: options.TournamentLifecycle,
		hostStartup:         options.HostStartup,
		hostResources:       hoststats.NewSampler(),
	}
	if rooms.directory != nil {
		api.hostResources = rooms.directory.sampler
	}
	api.deletions = store.accountDeletion(options.PurgeGameData, api.retireAccountRooms)
	if options.HostStartup.CPUProfiling {
		api.cpuProfiler = hoststats.NewCPUProfiler()
	}
	if api.resetSender != nil {
		api.resetRequests = make(chan string, 64)
	}
	if api.emailVerificationSender != nil {
		api.emailVerificationRequests = make(chan emailVerificationRequest, 64)
	}
	for _, template := range options.Templates {
		if _, duplicate := api.templates[template.Key]; duplicate || template.Validate() != nil {
			return nil, ErrInvalid
		}
		template.Initial = slices.Clone(template.Initial)
		api.templates[template.Key] = template
	}
	if err := api.registerOperations(options.Operations, options.OperationHooks, !options.DisablePlayerBlocking); err != nil {
		return nil, err
	}
	collections, err := storage.DefineCollections(options.Collections)
	if err != nil {
		return nil, err
	}
	api.collections = collections
	if err := api.registerPlatforms(options.Platforms); err != nil {
		return nil, err
	}
	if err := api.registerPasswordSessions(options.GameDeviceTakeover, !options.DisableRegistration); err != nil {
		return nil, err
	}
	api.registerAccountRoutes()
	api.handle("GET /v1/client/release", func(w http.ResponseWriter, r *http.Request) error {
		return emptyResponse(w, api.requireClientRelease(r))
	})
	if !options.DisableGuestAccounts {
		api.registerGuestRoutes()
	}
	api.registerEmailVerificationRoutes()
	if err := api.registerAccountDataRoutes(!options.DisableSelfDeletion); err != nil {
		return nil, err
	}
	api.Protect("POST /v1/events", api.submitPlatformEvent)
	api.registerClientAnalytics()
	api.registerPasswordResetRoutes()
	api.registerUDPCredentialRoutes()
	if err := api.registerRoomRoutes(!options.DisablePersistentWorldGrants); err != nil {
		return nil, err
	}
	api.registerRoomMembershipRoute()
	api.registerRoomListingRoutes()
	api.registerModeAdmission()
	api.registerPartyRoutes()
	if err := api.registerMatchmakingRoutes(); err != nil {
		return nil, err
	}
	if err := api.registerEconomyRoutes(); err != nil {
		return nil, err
	}
	if err := api.registerOperationsEconomyRoutes(); err != nil {
		return nil, err
	}
	if err := api.registerSocialRoutes(!options.DisablePlayerBlocking); err != nil {
		return nil, err
	}
	if err := api.registerChatRoutes(); err != nil {
		return nil, err
	}
	if err := api.registerInboxRoutes(); err != nil {
		return nil, err
	}
	api.registerScoreboardRoutes()
	api.registerLeaderboardRoutes()
	api.registerAdminRoutes()
	api.registerHostRoutes()
	api.registerRealtimeDisconnectRouting()
	api.registerRoomSignalRoute()
	api.registerLiveRoutes()
	api.registerStreamRoutes()
	if err := api.registerStorageRoutes(); err != nil {
		return nil, err
	}
	if !api.disableAccountSaveSlots {
		api.registerSaveSlotRoutes()
	}
	if err := api.registerConfigRoutes(); err != nil {
		return nil, err
	}
	api.registerRuntimeSettings()
	api.registerOperatorSegments()
	if err := api.registerGuildRoutes(); err != nil {
		return nil, err
	}
	if err := api.registerTournamentRoutes(); err != nil {
		return nil, err
	}
	api.registerPlatformRoutes()
	if err := api.registerPurchaseRoutes(); err != nil {
		return nil, err
	}
	if err := api.registerOperatorPurchaseRoutes(); err != nil {
		return nil, err
	}
	if err := api.registerSubscriptionRoutes(); err != nil {
		return nil, err
	}
	if err := api.registerPlatformReportRoutes(); err != nil {
		return nil, err
	}
	api.handle("GET /healthz", func(w http.ResponseWriter, _ *http.Request) error {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return nil
	})
	api.handle("GET /readyz", func(w http.ResponseWriter, r *http.Request) error {
		if api.rooms.Draining() || !api.rooms.LeaseActive() || api.store.Ping(r.Context()) != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return nil
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
		return nil
	})
	if api.applicationMetrics != nil {
		api.applicationMetrics.seal()
	}
	if err := rooms.ConfigurePersistence(store); err != nil {
		return nil, err
	}
	rooms.events = options.Events
	return api, nil
}

// RunScoreboardResets runs registered settlements outside the host lease loop.
func (a *API) RunScoreboardResets(ctx context.Context) {
	if a.scoreboardResets != nil {
		a.scoreboardResets.Run(ctx, a.logger)
	}
}

// RunTournamentLifecycle runs trusted callbacks outside the host lease loop.
func (a *API) RunTournamentLifecycle(ctx context.Context) {
	if a.tournamentLifecycle != nil {
		a.tournamentLifecycle.Run(ctx, a.logger)
	}
}

func validOrigin(origin string) bool {
	value, err := url.Parse(origin)
	return err == nil && (value.Scheme == "https" || value.Scheme == "http") && value.Host != "" &&
		value.User == nil && value.Path == "" && value.RawQuery == "" && value.Fragment == ""
}

func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	measured := &meteredHTTPResponse{ResponseWriter: w}
	var body *meteredRequestBody
	if r.Body != nil && r.Body != http.NoBody {
		body = &meteredRequestBody{ReadCloser: r.Body}
		r.Body = body
	}
	a.httpMetrics.inFlight.Add(1)
	preflight, complete := false, false
	defer func() {
		a.httpMetrics.inFlight.Add(-1)
		var incoming uint64
		if body != nil {
			incoming = body.bytes
		}
		status := measured.status
		if status == 0 && complete {
			status = http.StatusOK
		}
		outgoing := measured.bytes
		if r.Method == http.MethodHead {
			outgoing = 0
		}
		a.httpMetrics.record(requestRoute(r, preflight), status, time.Since(started), incoming, outgoing)
	}()
	w = measured
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if origin := r.Header.Get("Origin"); origin != "" {
		w.Header().Add("Vary", "Origin")
		if origin == a.origin {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			if r.Method == http.MethodOptions {
				preflight = true
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key, "+clientReleaseHeader)
				w.WriteHeader(http.StatusNoContent)
				complete = true
				return
			}
		}
	}
	a.mux.ServeHTTP(w, r)
	complete = true
}

func (a *API) handle(pattern string, handler httpEndpoint) {
	a.handleWithin(pattern, 5*time.Second, handler)
}

func (a *API) handleWithin(pattern string, timeout time.Duration, handler httpEndpoint) {
	a.mux.Handle(pattern, a.endpointHandler(pattern, timeout, handler))
}

func (a *API) endpointHandler(pattern string, timeout time.Duration, handler httpEndpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		if err := handler(w, r.WithContext(ctx)); err != nil {
			a.writeError(w, pattern, err)
		}
	}
}

func (a *API) Protect(pattern string, handler PlayerHandler) {
	a.protectScope(pattern, "game", handler)
}

// ProtectRoom authenticates a game request before forwarding it by its room
// path parameter. A forwarded request never also runs the local handler.
func (a *API) ProtectRoom(pattern string, handler PlayerHandler) {
	a.Protect(pattern, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.RouteRoom(w, r, r.PathValue("room")); forwarded || err != nil {
			return err
		}
		return handler(w, r, user)
	})
}

// Public registers a gameplay resource independent of the caller or room state.
func (a *API) Public(pattern string, handler func(http.ResponseWriter, *http.Request) error) {
	a.handle(pattern, handler)
}

func (a *API) protectScope(pattern, scope string, handler accountEndpoint) {
	a.handle(pattern, func(w http.ResponseWriter, r *http.Request) error {
		user, err := a.authenticate(r, scope)
		if err != nil {
			return err
		}
		return handler(w, r, user)
	})
}

func (a *API) authenticate(r *http.Request, scope string) (Identity, error) {
	if scope == "game" {
		if err := a.requireClientRelease(r); err != nil {
			return Identity{}, err
		}
	}
	user, err := httpapi.AuthenticateBearer(r, a.store.Authenticate)
	if err != nil {
		return Identity{}, err
	}
	if user.Scope != scope {
		return Identity{}, ErrForbidden
	}
	return user, nil
}

func (a *API) registerAccountRoutes() {
	a.Protect("GET /v1/accounts/me", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		_, err := runGameREST(a, r, user, "accounts.get", EmptyOperationInput{},
			func(context.Context, EmptyOperationInput) (AccountHookView, error) {
				return accountHookView(user.Account), nil
			})
		return Respond(w, user, err)
	})
	a.Protect("PATCH /v1/accounts/me", a.updateOwnAccountDisplayName)
	a.Protect("GET /v1/templates", func(w http.ResponseWriter, _ *http.Request, _ Identity) error {
		templates := make([]CharacterTemplate, 0, len(a.templates))
		for _, key := range slices.Sorted(maps.Keys(a.templates)) {
			templates = append(templates, a.templates[key])
		}
		writeJSON(w, http.StatusOK, templates)
		return nil
	})
	a.Protect("GET /v1/characters", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		characters, err := a.store.Characters(r.Context(), user.ID)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, characters)
		return nil
	})
}

const maxJSONBodyBytes = httpjson.MaxBodyBytes

func ReadJSON(w http.ResponseWriter, r *http.Request, output any) error {
	if err := httpjson.Read(w, r, output); err != nil {
		return ErrInvalid
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	httpjson.Write(w, status, body)
}

var errRateLimited = postgres.ErrLimit

func (a *API) writeError(w http.ResponseWriter, pattern string, err error) {
	status, code := http.StatusInternalServerError, "internal"
	message := err.Error()
	var appError *HTTPError
	switch {
	case errors.Is(err, ErrInvalid), errors.Is(err, httpjson.ErrInvalid), errors.Is(err, staff.ErrInvalid), errors.Is(err, tournaments.ErrInvalid), errors.Is(err, identity.ErrInvalidPassword), errors.Is(err, scoreboards.ErrInvalid), errors.Is(err, configs.ErrInvalid), errors.Is(err, guilds.ErrInvalid), errors.Is(err, inbox.ErrInvalid), errors.Is(err, netcode.ErrInvalidAdmission):
		status, code = http.StatusBadRequest, "invalid"
	case errors.Is(err, ErrUnauthorized):
		status, code = http.StatusUnauthorized, "unauthorized"
	case errors.Is(err, identity.ErrInvalidResetCode):
		status, code = http.StatusBadRequest, "invalid_reset_code"
	case errors.Is(err, staff.ErrInvalidInvitation):
		status, code = http.StatusBadRequest, "invalid_operator_invitation"
	case errors.Is(err, staff.ErrInvitationMFAUnavailable):
		status, code = http.StatusServiceUnavailable, "mfa_unavailable"
	case errors.Is(err, identity.ErrInvalidEmailVerificationCode):
		status, code = http.StatusBadRequest, "invalid_email_verification_code"
	case errors.Is(err, identity.ErrOperatorPasswordChange):
		status, code = http.StatusForbidden, "operator_password_change_required"
	case errors.Is(err, errResetUnavailable):
		status, code = http.StatusServiceUnavailable, "password_recovery_unavailable"
	case errors.Is(err, identity.ErrAccountProofRejected):
		status, code = http.StatusForbidden, "account_proof_rejected"
	case errors.Is(err, ErrForbidden), errors.Is(err, admission.ErrForbidden), errors.Is(err, identity.ErrOperatorPasswordTarget), errors.Is(err, guilds.ErrForbidden), errors.Is(err, inbox.ErrForbidden):
		status, code = http.StatusForbidden, "forbidden"
	case errors.Is(err, ErrNotFound), errors.Is(err, staff.ErrNotFound), errors.Is(err, tournaments.ErrNotFound), errors.Is(err, scoreboards.ErrNotFound), errors.Is(err, configs.ErrNotFound), errors.Is(err, guilds.ErrNotFound), errors.Is(err, inbox.ErrNotFound):
		status, code = http.StatusNotFound, "not_found"
	case errors.Is(err, netcode.ErrRoomClosed):
		status, code = http.StatusGone, "room_closed"
	case errors.Is(err, netcode.ErrRoomFull):
		status, code = http.StatusConflict, "room_full"
	case errors.Is(err, tournaments.ErrFull):
		status, code = http.StatusConflict, "tournament_full"
	case errors.Is(err, tournaments.ErrCanceled):
		status, code = http.StatusConflict, "tournament_canceled"
	case errors.Is(err, tournaments.ErrSettled):
		status, code = http.StatusConflict, "tournament_settled"
	case errors.Is(err, tournaments.ErrAttemptsExhausted):
		status, code = http.StatusConflict, "tournament_attempts_exhausted"
	case errors.Is(err, tournaments.ErrEntryDisqualified):
		status, code = http.StatusConflict, "tournament_entry_disqualified"
	case errors.Is(err, identity.ErrUsernameTaken):
		status, code = http.StatusConflict, "username_taken"
	case errors.Is(err, netcode.ErrIdentityInUse), errors.Is(err, tournaments.ErrConflict), errors.Is(err, ErrConflict), errors.Is(err, staff.ErrConflict), errors.Is(err, scoreboards.ErrConflict), errors.Is(err, configs.ErrConflict), errors.Is(err, guilds.ErrConflict), errors.Is(err, inbox.ErrConflict):
		status, code = http.StatusConflict, "conflict"
	case errors.As(err, &appError):
		status, code = appError.Status, appError.Code
	case errors.Is(err, admission.ErrPaused):
		status, code = http.StatusConflict, "mode_paused"
	case errors.Is(err, admission.ErrVisitsClosed):
		status, code = http.StatusConflict, "world_visits_closed"
	case errors.Is(err, admission.ErrVisitRequestPending):
		status, code = http.StatusConflict, "world_visit_request_pending"
	case errors.Is(err, admission.ErrWorldOwnerOffline):
		status, code = http.StatusConflict, "world_owner_offline"
	case errors.Is(err, netcode.ErrRoomLocked):
		status, code = http.StatusConflict, "room_locked"
	case errors.Is(err, errRateLimited), errors.Is(err, identity.ErrOperatorPasswordLocked), errors.Is(err, netcode.ErrRoomBusy):
		status, code = http.StatusTooManyRequests, "busy"
	case errors.Is(err, errPlatformUnavailable):
		status, code = http.StatusServiceUnavailable, "platform_unavailable"
	case errors.Is(err, errPlatformOrderReversed):
		status, code, message = http.StatusConflict, "platform_order_reversed", ""
	case errors.Is(err, commerce.ErrCancellationPending):
		status, code, message = http.StatusConflict, "platform_subscription_cancel_pending", ""
	case errors.Is(err, assets.ErrReconciliationUnavailable):
		status, code = http.StatusConflict, "asset_reconciliation_unavailable"
	case errors.Is(err, roomdirectory.ErrUnavailable):
		status, code = http.StatusServiceUnavailable, "host_unavailable"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		status, code = http.StatusServiceUnavailable, "timeout"
	default:
		a.logger.Error("HTTP request failed", "route", pattern, "error", err)
	}
	if status == http.StatusInternalServerError {
		message = "server could not complete the request"
	}
	writeJSON(w, status, map[string]string{"code": code, "message": message})
}

type authLimiter struct {
	mu       sync.Mutex
	deadline time.Time
	counts   map[string]int
}

func (a *API) rateAuth(handler httpEndpoint) httpEndpoint {
	return func(w http.ResponseWriter, r *http.Request) error {
		address := authClientAddress(r, a.trustedProxyCIDRs)
		now := time.Now()
		a.login.mu.Lock()
		if now.After(a.login.deadline) {
			a.login.deadline = now.Add(time.Minute)
			a.login.counts = make(map[string]int)
		}
		count := a.login.counts[address]
		limited := count >= 30 || count == 0 && len(a.login.counts) >= 4096
		if !limited {
			a.login.counts[address] = count + 1
		}
		a.login.mu.Unlock()
		if limited {
			return errRateLimited
		}
		return handler(w, r)
	}
}

// HTTPError carries an application-defined error through the authenticated HTTP endpoint.
type HTTPError = httpapi.HTTPError
