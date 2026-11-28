package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/outbox"
)

type ManagedRoom struct {
	RoomView
	Members []netcode.RoomMember `json:"members"`
	Metrics netcode.RoomMetrics  `json:"metrics"`
	Failure string               `json:"failure,omitempty"`
}

type Dashboard struct {
	Node           Node                        `json:"node"`
	Draining       bool                        `json:"draining"`
	Accounts       int                         `json:"accounts"`
	Online         int                         `json:"online"`
	Rooms          []ManagedRoom               `json:"rooms"`
	Modes          []ModeView                  `json:"modes"`
	QueuedGroups   int                         `json:"queued_groups"`
	PendingRewards int                         `json:"pending_rewards"`
	EffectJournal  *outbox.Stats               `json:"effect_journal,omitempty"`
	ReceiveQuota   netcode.ReceiveQuotaMetrics `json:"receive_quota"`
	Goroutines     int                         `json:"goroutines"`
}

func (a *API) registerAdminRoutes() {
	a.registerAccountNoteRoutes()
	a.registerOperationsEconomyRoutes()
	a.registerOperatorMFARoutes()
	a.registerOperatorPasswordRoutes()
	a.registerOperatorACL()
	a.registerOperatorStaff()
	a.registerRoomInspection()
	a.registerHostConfig()
	a.registerHostResources()
	a.registerHostPlacement()
	a.registerOperatorStorageReads()
	a.registerOperatorStorageWrites()
	a.registerAnnouncementRoutes()
	a.registerOperatorNotificationRoutes()
	a.registerOperatorRankingRoutes()
	a.handle("POST /v1/admin/sessions", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Email    string `json:"email"`
			Password string `json:"password"`
			Code     string `json:"code"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		session, err := a.store.loginOperator(r.Context(), a.operatorMFA, input.Email, input.Password, input.Code)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, session)
		return nil
	}))
	a.operatorSession("DELETE /v1/admin/sessions/current", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		return emptyResponse(w, a.store.Logout(r.Context(), user))
	})
	a.operator("GET /v1/admin/dashboard", "rooms.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		if forwarded, err := a.routeHost(w, r, r.URL.Query().Get("node")); forwarded || err != nil {
			return err
		}
		data, err := a.dashboard(r)
		return Respond(w, data, err)
	})
	a.operator("GET /v1/admin/nodes", "rooms.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		hosts, err := a.hostNodes(r.Context())
		return Respond(w, hosts, err)
	})
	a.operator("GET /v1/admin/accounts", "accounts.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		people, err := a.store.adminAccounts(r.Context(), r.URL.Query().Get("search"))
		return Respond(w, people, err)
	})
	a.operator("POST /v1/admin/accounts/{account}/ban", "accounts.ban", a.banHandler)
	a.operator("DELETE /v1/admin/accounts/{account}/ban", "accounts.ban", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		id := r.PathValue("account")
		err := a.store.audit(r.Context(), user, "remove_ban", id, nil, func() error {
			if err := a.store.banAccount(r.Context(), user, id, nil); err != nil {
				return err
			}
			return a.rooms.EnforceBan(r.Context(), id, time.Time{})
		})
		return emptyResponse(w, err)
	})
	a.operator("PATCH /v1/admin/accounts/{account}/role", "accounts.role", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Role Role `json:"role"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		id := r.PathValue("account")
		return emptyResponse(w, a.store.audit(r.Context(), user, "change_role", id, input, func() error {
			return a.store.changeRole(r.Context(), user, id, input.Role)
		}))
	})
	a.operator("POST /v1/admin/rooms/{room}/kick", "rooms.kick", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.RouteRoom(w, r, r.PathValue("room")); forwarded || err != nil {
			return err
		}
		var input struct {
			Character string `json:"character_id"`
		}
		if err := ReadJSON(w, r, &input); err != nil || !ValidKey(input.Character, 64) {
			return ErrInvalid
		}
		room := r.PathValue("room")
		return emptyResponse(w, a.store.audit(r.Context(), user, "kick", room, input, func() error {
			return a.rooms.Leave(r.Context(), room, input.Character)
		}))
	})
	a.operator("DELETE /v1/admin/rooms/{room}", "rooms.close", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		id := r.PathValue("room")
		if forwarded, err := a.RouteRoom(w, r, id); forwarded || err != nil {
			return err
		}
		return emptyResponse(w, a.store.audit(r.Context(), user, "close_room", id, nil, func() error {
			return a.rooms.Close(r.Context(), id, user.ID, true)
		}))
	})
	a.operator("POST /v1/admin/node/drain", "nodes.drain", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.routeHost(w, r, r.URL.Query().Get("node")); forwarded || err != nil {
			return err
		}
		return emptyResponse(w, a.store.audit(r.Context(), user, "drain_node", a.rooms.node.ID, nil, func() error {
			return a.rooms.Drain(r.Context())
		}))
	})
	a.operator("GET /v1/admin/audit", "audit.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		query := r.URL.Query()
		filter := auditFilter{Actor: query.Get("actor_id"), Action: query.Get("action"), Target: query.Get("target"), Limit: 100}
		var err error
		if raw := query.Get("before"); raw != "" {
			if filter.Before, err = strconv.ParseUint(raw, 10, 64); err != nil {
				return ErrInvalid
			}
		}
		if raw := query.Get("limit"); raw != "" {
			if filter.Limit, err = strconv.Atoi(raw); err != nil {
				return ErrInvalid
			}
		}
		if raw := query.Get("from"); raw != "" {
			if filter.From, err = time.Parse(time.RFC3339Nano, raw); err != nil {
				return ErrInvalid
			}
		}
		if raw := query.Get("until"); raw != "" {
			if filter.Until, err = time.Parse(time.RFC3339Nano, raw); err != nil {
				return ErrInvalid
			}
		}
		history, err := a.store.auditHistory(r.Context(), filter)
		return Respond(w, history, err)
	})
	a.operator("GET /v1/admin/chat", "chat.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		messages, err := a.store.adminChat(r.Context())
		return Respond(w, messages, err)
	})
	a.operator("DELETE /v1/admin/chat/{message}", "chat.delete", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		id := r.PathValue("message")
		message, err := strconv.ParseUint(id, 10, 64)
		if err != nil || message == 0 {
			return ErrInvalid
		}
		return emptyResponse(w, a.store.audit(r.Context(), user, "remove_chat", id, nil, func() error {
			return a.store.removeChat(r.Context(), message)
		}))
	})
	a.operator("POST /v1/admin/seasons", "seasons.write", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Mode     string    `json:"mode"`
			Name     string    `json:"name"`
			StartsAt time.Time `json:"starts_at"`
			EndsAt   time.Time `json:"ends_at"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		if _, found := a.rooms.modes[input.Mode]; !found {
			return ErrNotFound
		}
		var season Season
		err := a.store.audit(r.Context(), user, "create_season", input.Mode, input, func() error {
			var err error
			season, err = a.store.CreateSeason(r.Context(), input.Mode, input.Name, input.StartsAt, input.EndsAt)
			return err
		})
		return Respond(w, season, err)
	})
	a.operator("GET /v1/admin/seasons/{mode}", "seasons.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		seasons, err := a.store.Seasons(r.Context(), r.PathValue("mode"))
		return Respond(w, seasons, err)
	})
	a.operator("GET /metrics", "metrics.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		if forwarded, err := a.routeHost(w, r, r.URL.Query().Get("node")); forwarded || err != nil {
			return err
		}
		data, err := a.dashboard(r)
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		fmt.Fprintf(w, "astra_accounts %d\nastra_online %d\nastra_rooms %d\nastra_pending_rewards %d\nastra_matchmaking_groups %d\n",
			data.Accounts, data.Online, len(data.Rooms), data.PendingRewards, data.QueuedGroups)
		if a.rooms.network != nil {
			writeTickDurations(w, a.rooms.network.TickDurations())
			writeReceiveQuotaMetrics(w, data.ReceiveQuota)
		}
		writeRegionMetrics(w, data.Rooms)
		a.live.writeMetrics(w)
		writeHostResourcesMetrics(w, a.hostResources.Snapshot(), a.rooms.peerCount())
		if journal := data.EffectJournal; journal != nil {
			fmt.Fprintf(w, "astra_effect_journal_pending %d\nastra_effect_journal_capacity %d\n", journal.Pending, journal.MaxPending)
		}
		for _, room := range data.Rooms {
			fmt.Fprintf(w, "astra_room_tick{room=%q} %d\nastra_room_step_milliseconds{room=%q} %f\n"+
				"astra_room_dropped_inputs_total{room=%q} %d\n", room.ID, room.Metrics.Tick, room.ID,
				room.Metrics.MeanStepMillis, room.ID, room.Metrics.DroppedInputs)
			fmt.Fprintf(w, "astra_room_pong_replies_total{room=%q} %d\n"+
				"astra_room_rewind_views_total{room=%q} %d\nastra_room_rewind_fallbacks_total{room=%q} %d\n",
				room.ID, room.Metrics.PongReplies, room.ID, room.Metrics.ViewSamples, room.ID, room.Metrics.ViewFallbacks)
		}
		return nil
	})
}

func writeTickDurations(w io.Writer, histogram netcode.TickDurationHistogram) {
	const name = "astra_room_tick_duration_seconds"
	fmt.Fprintln(w, "# HELP "+name+" Wall time spent advancing one successful room simulation tick.")
	fmt.Fprintln(w, "# TYPE "+name+" histogram")
	for _, bucket := range histogram.Buckets {
		limit := strconv.FormatFloat(bucket.UpperBound.Seconds(), 'f', -1, 64)
		fmt.Fprintf(w, name+"_bucket{le=%q} %d\n", limit, bucket.Count)
	}
	fmt.Fprintf(w, name+"_bucket{le=\"+Inf\"} %d\n"+name+"_sum %g\n"+name+"_count %d\n",
		histogram.Count, histogram.SumSeconds, histogram.Count)
}

func writeReceiveQuotaMetrics(w io.Writer, quota netcode.ReceiveQuotaMetrics) {
	fmt.Fprintln(w, "# TYPE astra_receive_quota_hits_total counter")
	fmt.Fprintf(w, "astra_receive_quota_hits_total{limit=\"messages\"} %d\nastra_receive_quota_hits_total{limit=\"bytes\"} %d\n",
		quota.MessageLimitHits, quota.ByteLimitHits)
	fmt.Fprintln(w, "# TYPE astra_receive_quota_unreliable_drops_total counter")
	fmt.Fprintf(w, "astra_receive_quota_unreliable_drops_total %d\n", quota.UnreliableDrops)
	fmt.Fprintln(w, "# TYPE astra_receive_quota_closed_connections_total counter")
	fmt.Fprintf(w, "astra_receive_quota_closed_connections_total{cause=\"reliable\"} %d\n"+
		"astra_receive_quota_closed_connections_total{cause=\"sustained_unreliable\"} %d\n",
		quota.ReliableCloses, quota.SustainedUnreliableCloses)
}

func (a *API) banHandler(w http.ResponseWriter, r *http.Request, user Identity) error {
	var input struct {
		Minutes int    `json:"minutes"`
		Reason  string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	input.Reason = strings.TrimSpace(input.Reason)
	if input.Minutes < 1 || input.Minutes > 365*24*60 || len(input.Reason) == 0 || len(input.Reason) > 512 {
		return ErrInvalid
	}
	name := r.PathValue("account")
	until := time.Now().UTC().Add(time.Duration(input.Minutes) * time.Minute).Truncate(time.Microsecond)
	err := a.store.audit(r.Context(), user, "ban", name, input, func() error {
		if err := a.store.banAccount(r.Context(), user, name, &until); err != nil {
			return err
		}
		eviction, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Second)
		defer cancel()
		if err := a.matcher.Cancel(eviction, name); err != nil && !errors.Is(err, ErrConflict) {
			return err
		}
		return a.rooms.EnforceBan(eviction, name, until)
	})
	return emptyResponse(w, err)
}

func (a *API) dashboard(r *http.Request) (Dashboard, error) {
	data := Dashboard{Node: a.rooms.node, Draining: a.rooms.Draining(), Rooms: make([]ManagedRoom, 0),
		Modes: a.rooms.Modes(), Goroutines: runtime.NumGoroutine()}
	if a.rooms.network != nil {
		data.ReceiveQuota = a.rooms.network.ReceiveQuotaMetrics()
	}
	if a.effectStats != nil {
		stats := a.effectStats()
		data.EffectJournal = &stats
	}
	if err := a.store.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM accounts`).Scan(&data.Accounts); err != nil {
		return Dashboard{}, err
	}
	if err := a.store.db.QueryRowContext(r.Context(), `SELECT COUNT(DISTINCT p.account_id) FROM account_presence p
		JOIN auth_sessions s ON s.id = p.session_id WHERE p.expires_at > statement_timestamp() AND s.revoked_at IS NULL
		AND s.scope = 'game' AND s.access_expires > statement_timestamp()`).Scan(&data.Online); err != nil {
		return Dashboard{}, err
	}
	for _, view := range a.rooms.List("", "", true) {
		if room, found := a.rooms.localRoom(view.ID); found {
			entry := ManagedRoom{RoomView: view, Members: room.Members(), Metrics: room.Metrics()}
			if room.Err() != nil {
				entry.Failure = "房间运行失败"
			}
			data.Rooms = append(data.Rooms, entry)
		}
	}
	if a.rewards != nil {
		if err := a.store.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM reward_outbox`).Scan(&data.PendingRewards); err != nil {
			return Dashboard{}, err
		}
	}
	count, err := a.matcher.count(r.Context())
	data.QueuedGroups = count
	return data, err
}
