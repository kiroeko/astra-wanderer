package backend

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/hoststats"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type CharacterTemplate struct {
	Key                 string          `json:"key"`
	Name                string          `json:"name"`
	Initial             json.RawMessage `json:"-"`
	RequiresAcquisition bool            `json:"requires_acquisition,omitempty"`
}

func (t CharacterTemplate) Validate() error {
	if !ValidKey(t.Key, 64) || strings.TrimSpace(t.Name) == "" || !validName(t.Name) || !validSave(t.Initial) {
		return ErrInvalid
	}
	return nil
}

type APIOptions struct {
	AdminOrigin         string
	TrustedProxyCIDRs   []netip.Prefix
	Logger              *slog.Logger
	Templates           []CharacterTemplate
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
}

type API struct {
	store                     *Store
	rooms                     *Rooms
	mux                       *http.ServeMux
	origin                    string
	trustedProxyCIDRs         []netip.Prefix
	logger                    *slog.Logger
	templates                 map[string]CharacterTemplate
	collections               map[string]StorageCollection
	platforms                 map[string]PlatformConfig
	login                     authLimiter
	matcher                   Matchmaker
	rewards                   *RewardQueue
	effectStats               func() outbox.Stats
	resetSender               PasswordResetSender
	resetRequests             chan string
	guestAuthEnabled          bool
	emailVerificationSender   EmailVerificationSender
	emailVerificationRequests chan emailVerificationRequest
	exportGameData            AccountExportGameData
	importGameData            AccountImportGameData
	purgeGameData             AccountPurgeGameData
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
	api := &API{
		store: store, rooms: rooms, mux: http.NewServeMux(), logger: options.Logger,
		metricsKey:         newMetricsScrapeKey(options.MetricsScrapeToken),
		applicationMetrics: options.ApplicationMetrics,
		origin:             options.AdminOrigin, templates: make(map[string]CharacterTemplate, len(options.Templates)),
		trustedProxyCIDRs:       slices.Clone(options.TrustedProxyCIDRs),
		collections:             make(map[string]StorageCollection, len(options.Collections)),
		matcher:                 Matchmaker{rooms: rooms, store: store, logger: options.Logger, wake: make(chan struct{}, 1)},
		rewards:                 options.Rewards,
		effectStats:             options.EffectStats,
		resetSender:             options.PasswordReset,
		guestAuthEnabled:        options.GuestAuthEnabled,
		emailVerificationSender: options.VerifyEmail,
		exportGameData:          options.ExportGameData,
		importGameData:          options.ImportGameData,
		purgeGameData:           options.PurgeGameData,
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
	if err := api.registerOperations(options.Operations, options.OperationHooks); err != nil {
		return nil, err
	}
	for _, collection := range options.Collections {
		if _, exists := api.collections[collection.Key]; exists || !ValidKey(collection.Key, 48) {
			return nil, ErrInvalid
		}
		if err := ValidateStorageIndexes(collection.Indexes); err != nil {
			return nil, err
		}
		collection.Indexes = slices.Clone(collection.Indexes)
		for i := range collection.Indexes {
			index := &collection.Indexes[i]
			index.Filter = slices.Clone(index.Filter)
			for j := range index.Filter {
				index.Filter[j].Value = slices.Clone(index.Filter[j].Value)
			}
		}
		api.collections[collection.Key] = collection
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, collection := range options.Collections {
		if err := store.registerStorageIndexes(ctx, collection); err != nil {
			return nil, err
		}
	}
	if err := api.registerPlatforms(options.Platforms); err != nil {
		return nil, err
	}
	if err := api.bindPlatformCommerceScopes(); err != nil {
		return nil, err
	}
	rooms.store = store
	rooms.events = options.Events
	api.registerAccountRoutes()
	api.handle("GET /v1/client/release", func(w http.ResponseWriter, r *http.Request) error {
		return emptyResponse(w, api.requireClientRelease(r))
	})
	api.registerGuestRoutes()
	api.registerEmailVerificationRoutes()
	api.registerAccountDataRoutes()
	api.Protect("POST /v1/events", api.submitPlatformEvent)
	api.registerPasswordResetRoutes()
	api.registerUDPCredentialRoutes()
	api.registerRoomRoutes()
	api.registerRoomMembershipRoute()
	api.registerRoomListingRoutes()
	api.registerPartyRoutes()
	api.registerEconomyRoutes()
	api.registerSocialRoutes()
	api.registerScoreboardRoutes()
	api.registerLeaderboardRoutes()
	api.registerAdminRoutes()
	api.registerHostRoutes()
	api.registerRealtimeDisconnectRouting()
	api.registerRoomSignalRoute()
	api.registerLiveRoutes()
	api.registerStreamRoutes()
	api.registerStorageRoutes()
	api.registerSaveSlotRoutes()
	api.registerConfigRoutes()
	api.registerOperatorSegments()
	api.registerGuildRoutes()
	api.registerTournamentRoutes()
	api.registerPlatformRoutes()
	api.registerSubscriptionRoutes()
	api.registerPlatformReportRoutes()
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
	kind, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(kind, "Bearer") {
		return Identity{}, ErrUnauthorized
	}
	user, err := a.store.Authenticate(r.Context(), token)
	if err != nil {
		return Identity{}, err
	}
	if user.Scope != scope {
		return Identity{}, ErrForbidden
	}
	return user, nil
}

func (a *API) registerAccountRoutes() {
	a.handle("POST /v1/accounts", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Email       string `json:"email"`
			DisplayName string `json:"display_name"`
			Password    string `json:"password"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		account, err := runAccountREST(a, r, "accounts.create", OperationCaller{}, DisplayNameHookInput{input.DisplayName},
			func(ctx context.Context, projected DisplayNameHookInput) (Account, error) {
				return a.store.CreateAccount(ctx, input.Email, projected.DisplayName, input.Password, Player)
			})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, account)
		return nil
	}))
	a.handle("POST /v1/sessions", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		if err := a.requireClientRelease(r); err != nil {
			return err
		}
		var input struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		session, err := runSessionREST(a, r, "sessions.login", OperationCaller{}, EmptyOperationInput{},
			func(ctx context.Context, _ EmptyOperationInput) (Session, error) {
				return a.store.Login(ctx, input.Email, input.Password)
			})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, session)
		return nil
	}))
	a.handle("POST /v1/sessions/refresh", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Token string `json:"refresh_token"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		session, err := a.refreshSessionREST(r, input.Token)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, session)
		return nil
	}))
	a.Protect("DELETE /v1/sessions/current", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "sessions.logout", EmptyOperationInput{},
			func(ctx context.Context, _ EmptyOperationInput) error { return a.store.Logout(ctx, user) }))
	})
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

func (a *API) registerRoomRoutes() {
	a.registerPersonalWorldRoutes()
	a.Protect("GET /v1/rooms/{room}/members/{character}/reconnect", a.locateRoomSeat)
	a.Protect("POST /v1/rooms/join", a.joinExistingRoom)
	a.Protect("POST /v1/rooms/join-or-create", a.joinOrCreateRoom)
	a.Protect("POST /v1/rooms/lookup", a.lookupRooms)
	a.Protect("GET /v1/rooms/page", a.listRoomPage)
	a.Protect("GET /v1/modes", func(w http.ResponseWriter, _ *http.Request, _ Identity) error {
		writeJSON(w, http.StatusOK, a.rooms.Modes())
		return nil
	})
	a.Protect("GET /v1/rooms", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		query, err := readRoomQuery(r.URL.Query())
		if err != nil {
			return err
		}
		input := RoomListHookInput{Mode: query.Mode, Sort: query.Sort, Labels: query.Labels, Limit: query.Limit,
			Offset: query.Offset, MinSeats: query.MinSeats, PublicOnly: query.PublicOnly}
		rooms, err := runGameREST(a, r, user, "rooms.list", input, func(ctx context.Context, projected RoomListHookInput) ([]roomdirectory.RoomView, error) {
			query, err := projected.query()
			if err != nil {
				return nil, err
			}
			if input.PublicOnly || projected.PublicOnly {
				rooms, _, err := a.rooms.readPublicRoomDirectory(ctx, query, nil)
				return rooms, err
			}
			return a.rooms.search(ctx, user.ID, query)
		})
		return Respond(w, rooms, err)
	})
	a.Protect("GET /v1/rooms/{room}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		target := RoomTargetHookInput{r.PathValue("room")}
		room, err := runGameREST(a, r, user, "rooms.get", target, func(ctx context.Context, projected RoomTargetHookInput) (roomdirectory.RoomView, error) {
			if projected != target {
				return roomdirectory.RoomView{}, ErrInvalid
			}
			room, err := a.rooms.lookup(ctx, target.RoomID)
			if err == nil && room.Personal {
				_, err = a.store.personalWorld(ctx, room.WorldID, user.ID)
			}
			return room, err
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, room)
		return nil
	})
	a.Protect("POST /v1/rooms", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input roomdirectory.CreateRoom
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		if input.Personal {
			return ErrInvalid
		}
		room, err := a.rooms.Create(r.Context(), user.ID, input, r.Header.Get("Idempotency-Key"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, room)
		return nil
	})
	a.Protect("POST /v1/rooms/{room}/reservations", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.RouteRoom(w, r, r.PathValue("room")); forwarded || err != nil {
			return err
		}
		var input struct {
			Character string `json:"character_id"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		character, err := a.store.Character(r.Context(), user.ID, input.Character)
		if err != nil {
			return err
		}
		character.roomAccess = roomAccessFor(user)
		grants, err := a.rooms.Reserve(r.Context(), r.PathValue("room"), []Character{character})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, grants[0])
		return nil
	})
	a.Protect("DELETE /v1/rooms/{room}/members/{character}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.RouteRoom(w, r, r.PathValue("room")); forwarded || err != nil {
			return err
		}
		character, err := a.store.Character(r.Context(), user.ID, r.PathValue("character"))
		if err != nil {
			return err
		}
		if err := a.rooms.Leave(r.Context(), r.PathValue("room"), character.ID); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	a.Protect("DELETE /v1/rooms/{room}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.RouteRoom(w, r, r.PathValue("room")); forwarded || err != nil {
			return err
		}
		if err := a.rooms.Close(r.Context(), r.PathValue("room"), user.ID, false); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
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

var errRateLimited = errors.New("request limit reached")

func (a *API) writeError(w http.ResponseWriter, pattern string, err error) {
	status, code := http.StatusInternalServerError, "internal"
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
	case errors.Is(err, ErrForbidden), errors.Is(err, identity.ErrOperatorPasswordTarget), errors.Is(err, guilds.ErrForbidden), errors.Is(err, inbox.ErrForbidden):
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
	case errors.Is(err, netcode.ErrIdentityInUse), errors.Is(err, tournaments.ErrConflict), errors.Is(err, ErrConflict), errors.Is(err, staff.ErrConflict), errors.Is(err, scoreboards.ErrConflict), errors.Is(err, configs.ErrConflict), errors.Is(err, guilds.ErrConflict), errors.Is(err, inbox.ErrConflict):
		status, code = http.StatusConflict, "conflict"
	case errors.As(err, &appError):
		status, code = appError.Status, appError.Code
	case errors.Is(err, admission.ErrPaused):
		status, code = http.StatusConflict, "mode_paused"
	case errors.Is(err, netcode.ErrRoomLocked):
		status, code = http.StatusConflict, "room_locked"
	case errors.Is(err, errRateLimited), errors.Is(err, identity.ErrOperatorPasswordLocked), errors.Is(err, netcode.ErrRoomBusy):
		status, code = http.StatusTooManyRequests, "busy"
	case errors.Is(err, errPlatformUnavailable):
		status, code = http.StatusServiceUnavailable, "platform_unavailable"
	case errors.Is(err, roomdirectory.ErrUnavailable):
		status, code = http.StatusServiceUnavailable, "host_unavailable"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		status, code = http.StatusServiceUnavailable, "timeout"
	default:
		a.logger.Error("HTTP request failed", "route", pattern, "error", err)
	}
	message := err.Error()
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
type HTTPError struct {
	Status        int
	Code, Message string
}

func (e *HTTPError) Error() string { return e.Message }
