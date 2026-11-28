package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	seatAnalyticsIntake  = 256
	seatAnalyticsJournal = 4096
)

type SeatAnalyticsStats struct {
	Queued, Dropped, Journaled, JournalRejected uint64
	Pending                                     int
}

type seatObservation struct {
	mode string
	seat netcode.SeatLifecycleEvent
}

// SeatAnalytics buffers observations without blocking the authority. Once
// accepted by the disk journal, a record can survive the process and is
// idempotent on delivery. The pre-journal queue is bounded and best effort.
type SeatAnalytics struct {
	host     string
	logger   *slog.Logger
	journal  *outbox.Journal
	input    chan seatObservation
	stopping chan struct{}
	done     chan struct{}
	stop     sync.Once
	closeErr error

	queued, dropped, journaled, journalRejected atomic.Uint64
}

func OpenSeatAnalytics(store *Store, path, host string, logger *slog.Logger) (*SeatAnalytics, error) {
	if store == nil || !ValidKey(host, 64) {
		return nil, ErrInvalid
	}
	if logger == nil {
		logger = slog.Default()
	}
	recorder := &SeatAnalytics{host: host, logger: logger, input: make(chan seatObservation, seatAnalyticsIntake),
		stopping: make(chan struct{}), done: make(chan struct{})}
	journal, err := outbox.Open(path, map[string]outbox.Handler{seatAnalyticsMessage: store.persistSeatAnalytics},
		2*time.Second, seatAnalyticsJournal)
	if err != nil {
		return nil, err
	}
	recorder.journal = journal
	go recorder.run()
	return recorder, nil
}

// Observer binds the trusted mode. The returned callback does no I/O and
// only acquires a queue slot if immediately available.
func (r *SeatAnalytics) Observer(mode string) func(netcode.SeatLifecycleEvent) {
	return func(seat netcode.SeatLifecycleEvent) {
		if seat.Kind != netcode.SeatLinkDisconnected {
			r.offer(seatObservation{mode: mode, seat: seat})
		}
	}
}

func (r *SeatAnalytics) offer(event seatObservation) {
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

func (r *SeatAnalytics) Stats() SeatAnalyticsStats {
	return SeatAnalyticsStats{Queued: r.queued.Load(), Dropped: r.dropped.Load(), Journaled: r.journaled.Load(),
		JournalRejected: r.journalRejected.Load(), Pending: r.journal.Stats().Pending}
}

// Close stops and drains the memory queue to disk within the caller's wait
// budget. Stop the room producers before closing. Pending database delivery
// can be resumed by reopening the same file.
func (r *SeatAnalytics) Close(ctx context.Context) error {
	r.stop.Do(func() { close(r.stopping) })
	select {
	case <-r.done:
		return r.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *SeatAnalytics) run() {
	defer close(r.done)
	status := time.NewTicker(15 * time.Second)
	defer status.Stop()
	var priorDropped, priorRejected uint64
	var priorFailure time.Time
	report := func() {
		dropped, rejected := r.dropped.Load(), r.journalRejected.Load()
		delivery := r.journal.Stats()
		if dropped != priorDropped || rejected != priorRejected || delivery.LastErrorAt.After(priorFailure) {
			r.logger.Warn("Seat analytics delivery delayed or incomplete", "host", r.host, "dropped", dropped,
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

func (r *SeatAnalytics) journalObservation(observation seatObservation) {
	event, err := r.event(observation)
	if err == nil {
		var encoded []byte
		encoded, err = json.Marshal(event)
		if err == nil {
			work, cancel := context.WithTimeout(context.Background(), time.Second)
			err = r.journal.Submit(work, outbox.Message{Kind: seatAnalyticsMessage, Version: 1,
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

func (r *SeatAnalytics) event(observation seatObservation) (AnalyticsEvent, error) {
	seat := observation.seat
	kind := "seat." + string(seat.Kind)
	if !seatAnalyticsKind(kind) || !ValidKey(seat.Room, 64) || !ValidKey(observation.mode, 64) ||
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
	return AnalyticsEvent{Kind: kind, Key: hex.EncodeToString(key[:]), Mode: observation.mode, Room: seat.Room, Properties: properties}, err
}

func (s *Store) persistSeatAnalytics(ctx context.Context, m outbox.Message) error {
	var event AnalyticsEvent
	if m.Kind != seatAnalyticsMessage || m.Version != 1 || json.Unmarshal(m.Payload, &event) != nil ||
		!seatAnalyticsKind(event.Kind) || event.Account != "" || m.Key != event.Kind+"."+event.Key || m.Scope != event.Room {
		return ErrInvalid
	}
	_, err := s.trackAnalytics(ctx, event)
	return err
}
