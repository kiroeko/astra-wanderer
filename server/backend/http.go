package backend

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kiroeko/astra-wanderer/server/gameplay/combat"
	"github.com/kiroeko/astra-wanderer/server/internal/outbox"
	"github.com/kiroeko/astra-wanderer/server/netcode"
)

type CharacterTemplate struct {
	Key     string          `json:"key"`
	Name    string          `json:"name"`
	Initial json.RawMessage `json:"-"`
}

func (t CharacterTemplate) Validate() error {
	if !validKey(t.Key, 64) || strings.TrimSpace(t.Name) == "" || !validName(t.Name) || !validSave(t.Initial) {
		return ErrInvalid
	}
	return nil
}

// ValidateGameplay checks the fields read by the bundled modes. The original
// document, including mode-specific attributes and custom save data, is used at creation.
func (t CharacterTemplate) ValidateGameplay() error {
	if err := t.Validate(); err != nil {
		return err
	}
	var known struct {
		Level      *int                            `json:"level"`
		Experience int64                           `json:"experience"`
		Attributes combat.FighterAttributes        `json:"attributes"`
		Positions  map[string]combat.SpawnPosition `json:"positions"`
	}
	if err := json.Unmarshal(t.Initial, &known); err != nil || known.Level != nil && (*known.Level < 1 || *known.Level > 10_000) ||
		known.Experience < 0 || known.Experience > xpLimit {
		return errors.New("invalid initial level, experience, positions or combat attributes")
	}
	return (combat.PlayerProfile{Attributes: known.Attributes}).Validate()
}

type APIOptions struct {
	AdminOrigin   string
	Logger        *slog.Logger
	Templates     []CharacterTemplate
	Rewards       *RewardQueue
	EffectStats   func() outbox.Stats
	PasswordReset PasswordResetSender
	UDPAuthority  *UDPAuthority
	Collections   []StorageCollection
	Platforms     []PlatformConfig
}

type API struct {
	store         *Store
	rooms         *Rooms
	mux           *http.ServeMux
	origin        string
	logger        *slog.Logger
	templates     map[string]CharacterTemplate
	collections   map[string]StorageCollection
	platforms     map[string]PlatformConfig
	login         authLimiter
	matcher       Matchmaker
	rewards       *RewardQueue
	effectStats   func() outbox.Stats
	resetSender   PasswordResetSender
	resetRequests chan string
	udpAuthority  *UDPAuthority
	live          *liveHub
}

type httpEndpoint func(http.ResponseWriter, *http.Request) error
type accountEndpoint func(http.ResponseWriter, *http.Request, Identity) error

func NewAPI(store *Store, rooms *Rooms, options APIOptions) (*API, error) {
	if store == nil || rooms == nil || len(options.Templates) == 0 {
		return nil, ErrInvalid
	}
	if (rooms.node.UDPIdentity != "") != (options.UDPAuthority != nil) {
		return nil, ErrInvalid
	}
	if options.AdminOrigin != "" && !validOrigin(options.AdminOrigin) {
		return nil, ErrInvalid
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	api := &API{
		store: store, rooms: rooms, mux: http.NewServeMux(), logger: options.Logger,
		origin: options.AdminOrigin, templates: make(map[string]CharacterTemplate, len(options.Templates)),
		collections:  make(map[string]StorageCollection, len(options.Collections)),
		matcher:      Matchmaker{rooms: rooms, store: store},
		rewards:      options.Rewards,
		effectStats:  options.EffectStats,
		resetSender:  options.PasswordReset,
		udpAuthority: options.UDPAuthority,
		live:         newLiveHub(),
	}
	if api.resetSender != nil {
		api.resetRequests = make(chan string, 64)
	}
	for _, template := range options.Templates {
		if _, duplicate := api.templates[template.Key]; duplicate || template.Validate() != nil {
			return nil, ErrInvalid
		}
		template.Initial = slices.Clone(template.Initial)
		api.templates[template.Key] = template
	}
	for _, collection := range options.Collections {
		if _, exists := api.collections[collection.Key]; exists || !validKey(collection.Key, 48) {
			return nil, ErrInvalid
		}
		if err := ValidateStorageIndexes(collection.Indexes); err != nil {
			return nil, err
		}
		collection.Indexes = slices.Clone(collection.Indexes)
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
	rooms.store = store
	api.registerAccountRoutes()
	api.registerPasswordResetRoutes()
	api.registerUDPCredentialRoutes()
	api.registerRoomRoutes()
	api.registerPartyRoutes()
	api.registerEconomyRoutes()
	api.registerExplorationRoutes()
	api.registerFarmRoutes()
	api.registerSocialRoutes()
	api.registerLeaderboardRoutes()
	api.registerAdminRoutes()
	api.registerHostRoutes()
	api.registerLiveRoutes()
	api.registerStorageRoutes()
	api.registerConfigRoutes()
	api.registerGuildRoutes()
	api.registerTournamentRoutes()
	api.registerPlatformRoutes()
	api.handle("GET /healthz", func(w http.ResponseWriter, _ *http.Request) error {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return nil
	})
	api.handle("GET /readyz", func(w http.ResponseWriter, r *http.Request) error {
		if api.rooms.Draining() || api.store.Ping(r.Context()) != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return nil
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
		return nil
	})
	return api, nil
}

func (a *API) Maintain(ctx context.Context) {
	if d := a.rooms.directory; d != nil {
		if err := d.renew(ctx); err != nil {
			a.logger.Error("Room host lease renewal failed", "error", err)
		}
	}
	if err := a.rooms.Reap(ctx); err != nil {
		a.logger.Error("Room cleanup delayed", "error", err)
	}
	if err := a.rooms.refreshDirectory(ctx); err != nil {
		a.logger.Error("Room directory update delayed", "error", err)
	}
	if err := a.rooms.refreshWorlds(ctx); err != nil {
		a.logger.Error("Saved world update delayed", "error", err)
	}
	if err := a.FlushRewards(ctx); err != nil {
		a.logger.Error("Reward settlement delayed", "error", err)
	}
	if err := a.store.settleTournaments(ctx); err != nil {
		a.logger.Error("Tournament settlement delayed", "error", err)
	}
	if err := a.matcher.Tick(ctx); err != nil {
		a.logger.Warn("Matchmaking delayed", "error", err)
	}
}

func (a *API) FlushRewards(ctx context.Context) error {
	if a.rewards == nil {
		return nil
	}
	return a.rewards.Flush(ctx)
}

func (a *API) RewardWake() <-chan struct{} {
	if a.rewards == nil {
		return nil
	}
	return a.rewards.wake
}

func validOrigin(origin string) bool {
	value, err := url.Parse(origin)
	return err == nil && (value.Scheme == "https" || value.Scheme == "http") && value.Host != "" &&
		value.User == nil && value.Path == "" && value.RawQuery == "" && value.Fragment == ""
}

func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if origin := r.Header.Get("Origin"); origin != "" {
		w.Header().Add("Vary", "Origin")
		if origin == a.origin {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			if r.Method == http.MethodOptions {
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
	}
	a.mux.ServeHTTP(w, r)
}

func (a *API) handle(pattern string, handler httpEndpoint) {
	a.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := handler(w, r.WithContext(ctx)); err != nil {
			a.writeError(w, pattern, err)
		}
	})
}

func (a *API) protect(pattern string, handler accountEndpoint) {
	a.protectScope(pattern, "game", handler)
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
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		account, err := a.store.CreateAccount(r.Context(), input.Email, input.DisplayName, input.Password, Player)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, account)
		return nil
	}))
	a.handle("POST /v1/sessions", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		session, err := a.store.Login(r.Context(), input.Email, input.Password)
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
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		session, err := a.store.Refresh(r.Context(), input.Token)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, session)
		return nil
	}))
	a.protect("DELETE /v1/sessions/current", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := a.store.Logout(r.Context(), user); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	a.protect("GET /v1/accounts/me", func(w http.ResponseWriter, _ *http.Request, user Identity) error {
		writeJSON(w, http.StatusOK, user)
		return nil
	})
	a.protect("GET /v1/templates", func(w http.ResponseWriter, _ *http.Request, _ Identity) error {
		templates := make([]CharacterTemplate, 0, len(a.templates))
		for _, key := range slices.Sorted(maps.Keys(a.templates)) {
			templates = append(templates, a.templates[key])
		}
		writeJSON(w, http.StatusOK, templates)
		return nil
	})
	a.protect("GET /v1/characters", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		characters, err := a.store.Characters(r.Context(), user.ID)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, characters)
		return nil
	})
	a.protect("POST /v1/characters", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Name     string `json:"name"`
			Template string `json:"template"`
		}
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		template, found := a.templates[input.Template]
		if !found {
			return ErrInvalid
		}
		character, err := a.store.CreateCharacter(r.Context(), user.ID, input.Name, template.Key, template.Initial)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, character)
		return nil
	})
}

func (a *API) registerRoomRoutes() {
	a.protect("GET /v1/modes", func(w http.ResponseWriter, _ *http.Request, _ Identity) error {
		writeJSON(w, http.StatusOK, a.rooms.Modes())
		return nil
	})
	a.protect("GET /v1/rooms", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		query, err := readRoomQuery(r.URL.Query())
		if err != nil {
			return err
		}
		rooms, err := a.rooms.search(r.Context(), user.ID, query)
		return respond(w, rooms, err)
	})
	a.protect("GET /v1/rooms/{room}", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		room, err := a.rooms.lookup(r.Context(), r.PathValue("room"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, room)
		return nil
	})
	a.protect("POST /v1/rooms", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input CreateRoom
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		room, err := a.rooms.Create(r.Context(), user.ID, input, r.Header.Get("Idempotency-Key"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, room)
		return nil
	})
	a.protect("POST /v1/rooms/{room}/reservations", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.routeRoom(w, r, r.PathValue("room")); forwarded || err != nil {
			return err
		}
		var input struct {
			Character string `json:"character_id"`
		}
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		character, err := a.store.Character(r.Context(), user.ID, input.Character)
		if err != nil {
			return err
		}
		grants, err := a.rooms.Reserve(r.Context(), r.PathValue("room"), []Character{character})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, grants[0])
		return nil
	})
	a.protect("DELETE /v1/rooms/{room}/members/{character}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.routeRoom(w, r, r.PathValue("room")); forwarded || err != nil {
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
	a.protect("DELETE /v1/rooms/{room}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.routeRoom(w, r, r.PathValue("room")); forwarded || err != nil {
			return err
		}
		if err := a.rooms.Close(r.Context(), r.PathValue("room"), user.ID, false); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
}

func readJSON(w http.ResponseWriter, r *http.Request, output any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(output); err != nil {
		return ErrInvalid
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return ErrInvalid
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

var errRateLimited = errors.New("request limit reached")

func (a *API) writeError(w http.ResponseWriter, pattern string, err error) {
	status, code := http.StatusInternalServerError, "internal"
	switch {
	case errors.Is(err, ErrInvalid), errors.Is(err, netcode.ErrInvalidAdmission):
		status, code = http.StatusBadRequest, "invalid"
	case errors.Is(err, ErrUnauthorized):
		status, code = http.StatusUnauthorized, "unauthorized"
	case errors.Is(err, errInvalidResetCode):
		status, code = http.StatusBadRequest, "invalid_reset_code"
	case errors.Is(err, errResetUnavailable):
		status, code = http.StatusServiceUnavailable, "password_recovery_unavailable"
	case errors.Is(err, ErrForbidden):
		status, code = http.StatusForbidden, "forbidden"
	case errors.Is(err, ErrNotFound):
		status, code = http.StatusNotFound, "not_found"
	case errors.Is(err, netcode.ErrRoomClosed):
		status, code = http.StatusGone, "room_closed"
	case errors.Is(err, netcode.ErrRoomFull):
		status, code = http.StatusConflict, "room_full"
	case errors.Is(err, netcode.ErrIdentityInUse), errors.Is(err, ErrConflict):
		status, code = http.StatusConflict, "conflict"
	case errors.Is(err, errInteractionOutOfRange):
		status, code = http.StatusConflict, "interaction_out_of_range"
	case errors.Is(err, netcode.ErrRoomLocked):
		status, code = http.StatusConflict, "room_locked"
	case errors.Is(err, errRateLimited), errors.Is(err, netcode.ErrRoomBusy):
		status, code = http.StatusTooManyRequests, "busy"
	case errors.Is(err, errPlatformUnavailable):
		status, code = http.StatusServiceUnavailable, "platform_unavailable"
	case errors.Is(err, errHostUnavailable):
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
		address, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			address = r.RemoteAddr
		}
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
