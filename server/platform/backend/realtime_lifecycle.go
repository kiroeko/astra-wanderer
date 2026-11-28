package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type RealtimeTransport string

const (
	RealtimeLobbySSE       RealtimeTransport = "lobby_sse"
	RealtimeStreamSSE      RealtimeTransport = "stream_sse"
	RealtimeRoomGNS        RealtimeTransport = "room_gns"
	RealtimeDirectorySSE   RealtimeTransport = "room_directory_sse"
	RealtimePartySSE       RealtimeTransport = "party_sse"
	RealtimePresenceSSE    RealtimeTransport = "presence_sse"
	RealtimeConfigSSE      RealtimeTransport = "config_sse"
	RealtimeChatSSE        RealtimeTransport = "chat_sse"
	RealtimeRoomMembersSSE RealtimeTransport = "room_members_sse"
)

type RealtimeStage string

const (
	RealtimeStarted          RealtimeStage = "started"
	RealtimeResumed          RealtimeStage = "resumed"
	RealtimeEnded            RealtimeStage = "ended"
	RealtimeLinkDisconnected RealtimeStage = "link_disconnected"
)

type RealtimeEndReason string

const (
	RealtimeDisconnected      RealtimeEndReason = "disconnected"
	RealtimeHostShutdown      RealtimeEndReason = "host_shutdown"
	RealtimeAuthorizationLost RealtimeEndReason = "authorization_lost"
	RealtimeTransportError    RealtimeEndReason = "transport_error"
	RealtimeLeaseExpired      RealtimeEndReason = "lease_expired"
)

// RealtimeSessionEvent describes physical SSE connections or logical GNS seats.
// GNS starts, link disconnections, resumes and ends share an ID and increase Sequence.
// An SSE resume uses a new connection ID and retains the stream's PresenceID.
type RealtimeSessionEvent struct {
	ID           string
	Node         string
	Transport    RealtimeTransport
	Stage        RealtimeStage
	EndReason    RealtimeEndReason
	Sequence     uint64
	Room         string
	Mode         string
	Epoch        uint64
	Actor        netcode.ActorID
	Principal    string
	LinkVersion  uint64
	Stream       string
	PresenceID   string
	ChannelScope string
	Channel      string
	Resumed      bool
}

func realtimeFailureReason(err error) RealtimeEndReason {
	if errors.Is(err, context.Canceled) {
		return RealtimeDisconnected
	}
	if errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) {
		return RealtimeAuthorizationLost
	}
	return RealtimeTransportError
}

func (e *PlatformEvents) notifyRealtime(user Identity, event RealtimeSessionEvent, at time.Time) {
	if e == nil || e.queue == nil {
		return
	}
	// Admission and the room tick must stay independent of event consumers.
	_ = e.publish(e.lifetime, PlatformEvent{
		EventData: EventData{Name: "realtime.session_" + string(event.Stage)},
		Source:    EventFromRuntime, AccountID: user.ID, SessionID: user.SessionID, ReceivedAt: at, Realtime: &event,
	})
}

func (e *PlatformEvents) observeRoomSeats(node, mode string, previous func(netcode.SeatLifecycleEvent)) func(netcode.SeatLifecycleEvent) {
	return func(seat netcode.SeatLifecycleEvent) {
		stage := RealtimeStarted
		switch seat.Kind {
		case netcode.SeatResumed:
			stage = RealtimeResumed
		case netcode.SeatLeft:
			stage = RealtimeEnded
		case netcode.SeatLinkDisconnected:
			stage = RealtimeLinkDisconnected
		}
		e.notifyRealtime(Identity{}, RealtimeSessionEvent{
			ID: fmt.Sprintf("%s:%x:%d", seat.Room, seat.Epoch, seat.Actor), Node: node,
			Stage: stage, Transport: RealtimeRoomGNS, EndReason: RealtimeEndReason(seat.Reason), Sequence: seat.Sequence,
			Room: seat.Room, Mode: mode, Epoch: seat.Epoch, Actor: seat.Actor, Principal: seat.Principal,
			LinkVersion: seat.Link, Resumed: stage == RealtimeResumed,
		}, seat.ObservedAt)
		if previous != nil {
			previous(seat)
		}
	}
}

func (a *API) beginRealtimeHTTP(w http.ResponseWriter, writer *http.ResponseController, r *http.Request,
	user Identity, event RealtimeSessionEvent) (*http.Request, func(RealtimeEndReason)) {
	if event.ID == "" {
		event.ID = rand.Text()
	}
	ctx, cancel := context.WithCancelCause(r.Context())
	unregister := a.realtimeHTTP.register(event.ID, user, cancel)
	event.Node, event.Stage, event.Sequence = a.rooms.node.ID, RealtimeStarted, 1
	a.events.notifyRealtime(user, event, time.Now().UTC())
	return r.WithContext(ctx), func(reason RealtimeEndReason) {
		unregister()
		if cause, ok := context.Cause(ctx).(realtimeDisconnectCause); ok {
			reason = RealtimeEndReason(cause.reason)
			payload, _ := json.Marshal(struct {
				Reason RealtimeDisconnectReason `json:"reason"`
			}{cause.reason})
			writeLiveJSON(w, writer, "disconnected", payload)
		}
		cancel(nil)
		event.Stage, event.Sequence, event.EndReason = RealtimeEnded, 2, reason
		a.events.notifyRealtime(user, event, time.Now().UTC())
	}
}
