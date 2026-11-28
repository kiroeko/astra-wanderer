package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

type realtimeStreamSnapshot struct {
	Stream  RealtimeStream         `json:"stream"`
	Self    RealtimeStreamMember   `json:"self"`
	Members []RealtimeStreamMember `json:"members"`
	Cursor  int64                  `json:"cursor"`
	Resumed bool                   `json:"resumed"`
}

type realtimeStreamRoster struct {
	Self    RealtimeStreamMember   `json:"self"`
	Members []RealtimeStreamMember `json:"members"`
}

type realtimeStreamGap struct {
	After  int64 `json:"after"`
	Cursor int64 `json:"cursor"`
}

func (a *API) registerStreamRoutes() {
	const pattern = "GET /v1/streams/{stream}/live"
	a.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if err := a.streamRealtime(w, r); err != nil {
			a.writeError(w, pattern, err)
		}
	})
	a.Protect("PUT /v1/streams/{stream}/members/{presence}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var status RealtimeStreamStatus
		if err := ReadJSON(w, r, &status); err != nil {
			return err
		}
		return a.changeRealtimeStream(w, r, user, &status)
	})
	a.Protect("DELETE /v1/streams/{stream}/members/{presence}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		return a.changeRealtimeStream(w, r, user, nil)
	})
}

func (a *API) changeRealtimeStream(w http.ResponseWriter, r *http.Request, user Identity, status *RealtimeStreamStatus) error {
	access, ok := streamAccessHash(r)
	if !ok {
		return ErrUnauthorized
	}
	return emptyResponse(w, a.store.changeRealtimeStreamMembership(r.Context(), r.PathValue("stream"), r.PathValue("presence"), user, access, status))
}

func streamAccessHash(r *http.Request) ([32]byte, bool) {
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	return tokenHash(token)
}

func streamJoinOptions(r *http.Request) (RealtimeStreamStatus, streamResume, error) {
	query := r.URL.Query()
	hidden := query.Get("hidden")
	status := RealtimeStreamStatus{Hidden: hidden == "true"}
	cursor := streamResume{presence: query.Get("presence")}
	after := query.Get("after")
	if (hidden != "" && hidden != "true" && hidden != "false") || !validStreamStatus(status) || (cursor.presence == "") != (after == "") {
		return status, cursor, ErrInvalid
	}
	if after != "" {
		value, err := strconv.ParseInt(after, 10, 64)
		if err != nil || value < 0 || !validStreamID(cursor.presence) {
			return status, cursor, ErrInvalid
		}
		cursor.after = value
	}
	return status, cursor, nil
}

func (a *API) streamRealtime(w http.ResponseWriter, r *http.Request) error {
	setup, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	user, err := a.authenticate(r.WithContext(setup), "game")
	if err != nil {
		return err
	}
	access, ok := streamAccessHash(r)
	if !ok {
		return ErrUnauthorized
	}
	stream := r.PathValue("stream")
	if !validStreamID(stream) {
		return ErrInvalid
	}
	status, resume, err := streamJoinOptions(r)
	if err != nil {
		return err
	}
	listener, err := a.live.subscribe(user.ID, liveSubscription{watches: []liveWatch{{topic: streamTopic(stream)}}})
	if err != nil {
		return err
	}
	defer a.live.unsubscribe(listener)
	session, err := a.store.joinRealtimeStream(setup, stream, user, access, status, resume)
	if err != nil {
		return err
	}
	view, err := a.store.realtimeStreamProjection(setup, session)
	if err != nil {
		return err
	}
	cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	writer := http.NewResponseController(w)
	if !streamEvent(w, writer, "snapshot", realtimeStreamSnapshot{view.RealtimeStream, view.self, view.members, session.after, session.resumed}) {
		return nil
	}
	r, finishRealtime := a.beginRealtimeHTTP(w, writer, r, user, RealtimeSessionEvent{ID: session.lease.connection, Transport: RealtimeStreamSSE,
		Stream: stream, PresenceID: session.presence, Resumed: session.resumed})
	reason := RealtimeTransportError
	defer func() { finishRealtime(reason) }()
	if writeRealtimeMessages(w, writer, &session, view) {
		reason = a.runRealtimeStream(w, writer, r.Context(), listener, session, realtimeStreamRoster{view.self, view.members})
	}
	return nil
}

func streamEvent(w http.ResponseWriter, writer *http.ResponseController, event string, body any) bool {
	data, err := json.Marshal(body)
	return err == nil && writeLiveJSON(w, writer, event, data)
}

func writeRealtimeMessages(w http.ResponseWriter, writer *http.ResponseController, session *streamSession, view streamProjection) bool {
	var frame bytes.Buffer
	if session.after < view.minimumAfter {
		if !appendRealtimeFrame(&frame, "gap", realtimeStreamGap{session.after, view.minimumAfter}) {
			return false
		}
	}
	for _, message := range view.messages {
		if !appendRealtimeFrame(&frame, "message", message) {
			return false
		}
	}
	if frame.Len() != 0 {
		if writer.SetWriteDeadline(time.Now().Add(5*time.Second)) != nil {
			return false
		}
		if _, err := w.Write(frame.Bytes()); err != nil || writer.Flush() != nil || writer.SetWriteDeadline(time.Time{}) != nil {
			return false
		}
	}
	session.after, session.latest = view.reliable, view.latest
	return true
}

func appendRealtimeFrame(frame *bytes.Buffer, event string, value any) bool {
	data, err := json.Marshal(value)
	if err != nil {
		return false
	}
	frame.WriteString("event: " + event + "\ndata: ")
	frame.Write(data)
	frame.WriteString("\n\n")
	return true
}

func (a *API) runRealtimeStream(w http.ResponseWriter, writer *http.ResponseController, ctx context.Context,
	listener *liveClient, session streamSession, current realtimeStreamRoster) RealtimeEndReason {
	clock := time.NewTicker(streamRenew)
	defer clock.Stop()
	deadline := time.Now().Add(streamLease)
	for {
		renew := false
		select {
		case <-ctx.Done():
			// A dropped transport may resume this game session until its lease expires.
			return RealtimeDisconnected
		case <-a.live.done:
			return RealtimeHostShutdown
		case <-clock.C:
			renew = true
		case <-listener.wake:
			listener.updates.Swap(0)
		}
		check, cancel := context.WithTimeout(ctx, time.Second)
		if renew {
			err := a.store.renewRealtimeStream(check, session.lease)
			if err != nil {
				cancel()
				if errors.Is(err, ErrUnauthorized) {
					streamEvent(w, writer, "revoked", struct{}{})
					return RealtimeAuthorizationLost
				}
				if time.Now().After(deadline) {
					return RealtimeLeaseExpired
				}
				continue
			}
			deadline = time.Now().Add(streamLease)
		}
		next, err := a.store.realtimeStreamProjection(check, session)
		cancel()
		if errors.Is(err, ErrUnauthorized) {
			streamEvent(w, writer, "revoked", struct{}{})
			return RealtimeAuthorizationLost
		}
		if err != nil {
			continue
		}
		if (current.Self != next.self || !slices.Equal(current.Members, next.members)) &&
			!streamEvent(w, writer, "members", realtimeStreamRoster{next.self, next.members}) {
			return RealtimeTransportError
		}
		if !writeRealtimeMessages(w, writer, &session, next) || renew && !writeLive(w, writer, nil) {
			return RealtimeTransportError
		}
		current = realtimeStreamRoster{next.self, next.members}
	}
}
