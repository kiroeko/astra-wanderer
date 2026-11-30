package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
)

const (
	seatAnalyticsMessage = "seat_analytics"
	roomAnalyticsMessage = "room_analytics"
	roomAnalyticsIntake  = 256
	roomAnalyticsJournal = 4096
)

type RoomAnalyticsStats struct {
	Queued, Dropped, Journaled, JournalRejected uint64
	Pending                                     int
}

type roomObservation struct {
	mode  string
	seat  netcode.SeatLifecycleEvent
	event *roomEventObservation
}

type roomEventObservation struct {
	kind, room string
	epoch      uint64
	actor      netcode.ActorID
	tick       netcode.Tick
	observedAt time.Time
	detail     json.RawMessage
}

// RoomAnalytics buffers observations without blocking the authority. Once
// accepted by the disk journal, a record can survive the process and is
// idempotent on delivery. The pre-journal queue is bounded and best effort.
type RoomAnalytics struct {
	host     string
	logger   *slog.Logger
	journal  *outbox.Journal
	input    chan roomObservation
	stopping chan struct{}
	done     chan struct{}
	stop     sync.Once
	closeErr error

	queued, dropped, journaled, journalRejected atomic.Uint64
}

func OpenRoomAnalytics(store *Store, path, host string, logger *slog.Logger) (*RoomAnalytics, error) {
	if store == nil || !ValidKey(host, 64) {
		return nil, ErrInvalid
	}
	if logger == nil {
		logger = slog.Default()
	}
	recorder := &RoomAnalytics{host: host, logger: logger, input: make(chan roomObservation, roomAnalyticsIntake),
		stopping: make(chan struct{}), done: make(chan struct{})}
	journal, err := outbox.Open(path, map[string]outbox.Handler{
		seatAnalyticsMessage: store.persistRoomAnalytics,
		roomAnalyticsMessage: store.persistRoomAnalytics,
	}, 2*time.Second, roomAnalyticsJournal)
	if err != nil {
		return nil, err
	}
	recorder.journal = journal
	go recorder.run()
	return recorder, nil
}

// SeatObserver binds the trusted mode. The returned callback does no I/O and
// only acquires a queue slot if immediately available.
func (r *RoomAnalytics) SeatObserver(mode string) func(netcode.SeatLifecycleEvent) {
	return func(seat netcode.SeatLifecycleEvent) {
		if seat.Kind != netcode.SeatLinkDisconnected {
			r.offer(roomObservation{mode: mode, seat: seat})
		}
	}
}

// EventObserver queues ServerData from the selected trusted world event after
// the room has applied the frame. The host registers analyticsKind at startup.
func (r *RoomAnalytics) EventObserver(mode string, eventKind uint32, analyticsKind string) func(netcode.RoomEvents) error {
	return func(batch netcode.RoomEvents) error {
		for _, event := range batch.Events {
			if event.Kind == eventKind {
				r.offer(roomObservation{mode: mode, event: &roomEventObservation{
					kind: analyticsKind, room: batch.Room, epoch: batch.Epoch, actor: event.Source,
					tick: batch.Tick, observedAt: batch.OccurredAt, detail: event.ServerData,
				}})
			}
		}
		return nil
	}
}

func (r *RoomAnalytics) offer(event roomObservation) {
	select {
	case <-r.stopping:
		r.dropped.Add(1)
		return
	default:
	}
	select {
	case r.input <- event:
		r.queued.Add(1)
	default:
		r.dropped.Add(1)
	}
}

func (r *RoomAnalytics) Stats() RoomAnalyticsStats {
	return RoomAnalyticsStats{Queued: r.queued.Load(), Dropped: r.dropped.Load(), Journaled: r.journaled.Load(),
		JournalRejected: r.journalRejected.Load(), Pending: r.journal.Stats().Pending}
}

// Close stops and drains the memory queue to disk within the caller's wait
// budget. Stop the room producers before closing. Pending database delivery
// can be resumed by reopening the same file.
func (r *RoomAnalytics) Close(ctx context.Context) error {
	r.stop.Do(func() { close(r.stopping) })
	select {
	case <-r.done:
		return r.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *RoomAnalytics) run() {
	defer close(r.done)
	status := time.NewTicker(15 * time.Second)
	defer status.Stop()
	var priorDropped, priorRejected uint64
	var priorFailure time.Time
	report := func() {
		dropped, rejected := r.dropped.Load(), r.journalRejected.Load()
		delivery := r.journal.Stats()
		if dropped != priorDropped || rejected != priorRejected || delivery.LastErrorAt.After(priorFailure) {
			r.logger.Warn("Room analytics delivery delayed or incomplete", "host", r.host, "dropped", dropped,
				"journal_rejected", rejected, "pending", delivery.Pending, "delivery_error", delivery.LastError)
		}
		priorDropped, priorRejected, priorFailure = dropped, rejected, delivery.LastErrorAt
	}
	for {
		select {
		case event := <-r.input:
			r.journalObservation(event)
		case <-status.C:
			report()
		case <-r.stopping:
			for {
				select {
				case event := <-r.input:
					r.journalObservation(event)
				default:
					report()
					r.closeErr = r.journal.Close()
					return
				}
			}
		}
	}
}

func (r *RoomAnalytics) journalObservation(observation roomObservation) {
	event, messageKind, err := r.analyticsEvent(observation)
	if err == nil {
		var encoded []byte
		encoded, err = json.Marshal(event)
		if err == nil {
			work, cancel := context.WithTimeout(context.Background(), time.Second)
			err = r.journal.Submit(work, outbox.Message{Kind: messageKind, Version: 1,
				Key: event.Kind + "." + event.Key, Scope: event.Room, Payload: encoded})
			cancel()
		}
	}
	if err != nil {
		r.journalRejected.Add(1)
		return
	}
	r.journaled.Add(1)
}

func (r *RoomAnalytics) analyticsEvent(observation roomObservation) (AnalyticsEvent, string, error) {
	if observation.event == nil {
		event, err := r.seatEvent(observation.mode, observation.seat)
		return event, seatAnalyticsMessage, err
	}
	data := observation.event
	key := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%d:%d", data.room, data.epoch, data.tick, data.actor)))
	properties, err := json.Marshal(struct {
		Host       string          `json:"host"`
		Epoch      string          `json:"epoch"`
		Actor      netcode.ActorID `json:"actor"`
		Tick       string          `json:"tick"`
		ObservedAt time.Time       `json:"observed_at"`
		Detail     json.RawMessage `json:"detail"`
	}{r.host, strconv.FormatUint(data.epoch, 10), data.actor, strconv.FormatUint(uint64(data.tick), 10), data.observedAt, data.detail})
	return AnalyticsEvent{Kind: data.kind, Key: hex.EncodeToString(key[:]), Mode: observation.mode, Room: data.room, Properties: properties}, roomAnalyticsMessage, err
}

func (r *RoomAnalytics) seatEvent(mode string, seat netcode.SeatLifecycleEvent) (AnalyticsEvent, error) {
	kind := "seat." + string(seat.Kind)
	if !seatAnalyticsKind(kind) || !ValidKey(seat.Room, 64) || !ValidKey(mode, 64) ||
		seat.Actor == 0 || seat.Epoch == 0 || seat.Sequence == 0 || seat.Link == 0 || seat.ObservedAt.IsZero() {
		return AnalyticsEvent{}, ErrInvalid
	}
	epoch := strconv.FormatUint(seat.Epoch, 10)
	keySource := seat.Room + ":" + epoch + ":" + strconv.FormatUint(uint64(seat.Actor), 10)
	link := strconv.FormatUint(seat.Link, 10)
	if seat.Kind == netcode.SeatResumed {
		keySource += ":" + link
	}
	key := sha256.Sum256([]byte(keySource))
	properties, err := json.Marshal(struct {
		Host       string                  `json:"host"`
		Epoch      string                  `json:"epoch"`
		Actor      netcode.ActorID         `json:"actor"`
		Sequence   string                  `json:"seat_sequence"`
		Link       string                  `json:"link"`
		Tick       string                  `json:"tick"`
		Reason     netcode.SeatLeaveReason `json:"reason,omitempty"`
		ObservedAt time.Time               `json:"observed_at"`
	}{r.host, epoch, seat.Actor, strconv.FormatUint(seat.Sequence, 10), link,
		strconv.FormatUint(uint64(seat.Tick), 10), seat.Reason, seat.ObservedAt})
	return AnalyticsEvent{Kind: kind, Key: hex.EncodeToString(key[:]), Mode: mode, Room: seat.Room, Properties: properties}, err
}

func (s *Store) persistRoomAnalytics(ctx context.Context, m outbox.Message) error {
	var event AnalyticsEvent
	if m.Version != 1 || json.Unmarshal(m.Payload, &event) != nil ||
		event.Account != "" || m.Key != event.Kind+"."+event.Key || m.Scope != event.Room {
		return ErrInvalid
	}
	switch m.Kind {
	case seatAnalyticsMessage:
		if !seatAnalyticsKind(event.Kind) {
			return ErrInvalid
		}
		_, err := s.trackAnalytics(ctx, event)
		return err
	case roomAnalyticsMessage:
		_, err := s.TrackAnalytics(ctx, event)
		return err
	default:
		return ErrInvalid
	}
}
