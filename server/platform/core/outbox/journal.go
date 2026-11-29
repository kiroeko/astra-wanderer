// Package outbox durably accepts independent messages and retries delivery after
// process failure. Handlers must be idempotent: a process can stop after a handler
// commits and before its message is removed from the journal.
package outbox

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	ErrFull     = errors.New("durable outbox is full")
	ErrConflict = errors.New("outbox key already has a different pending message")
	ErrClosed   = errors.New("durable outbox is closed")
	bucket      = []byte("outbox.v1")
)

type Message struct {
	Kind    string `json:"kind"`
	Version uint32 `json:"version"`
	Key     string `json:"key"`
	Scope   string `json:"scope"`
	Payload []byte `json:"payload"`
}

type Handler func(context.Context, Message) error

// BatchDelivery is optional. It combines already-ready messages of the same
// kind on the consumer side. Implementations must tolerate retry both together
// and individually if the transaction outcome is uncertain.
type BatchDelivery struct {
	Kind   string
	Handle func(context.Context, []Message) error
}

type Stats struct {
	Pending     int       `json:"pending"`
	MaxPending  int       `json:"max_pending"`
	LastError   string    `json:"last_error,omitempty"`
	LastErrorAt time.Time `json:"last_error_at,omitzero"`
}

type entry struct {
	identity string
	scope    string
	digest   [sha256.Size]byte
}

type submission struct {
	ctx  context.Context
	meta entry
	data []byte
	done chan error
}

type Journal struct {
	db       *bolt.DB
	handlers map[string]Handler
	batched  map[string]func(context.Context, []Message) error
	timeout  time.Duration

	// A reader holds life through the acknowledgement of its submitted write.
	life    sync.RWMutex
	closed  bool
	stopped chan struct{}
	cancel  context.CancelFunc
	writes  chan submission
	wake    chan struct{}
	wg      sync.WaitGroup

	mu      sync.Mutex
	pending map[uint64]entry
	byKey   map[string]uint64
	scopes  map[string]int
	stats   Stats
	latest  uint64
	changed chan struct{}
}

// Open locks one local file for this process and resumes durable unacknowledged
// deliveries. Closing releases the file; a new process must use this same file.
func Open(path string, handlers map[string]Handler, timeout time.Duration, maxPending int, batches ...BatchDelivery) (*Journal, error) {
	if path == "" || timeout <= 0 || maxPending <= 0 || len(handlers) == 0 {
		return nil, errors.New("outbox requires a file, handlers, a positive delivery timeout and capacity")
	}
	registered := make(map[string]Handler, len(handlers))
	for name, handler := range handlers {
		if name == "" || strings.ContainsRune(name, 0) || handler == nil {
			return nil, errors.New("invalid outbox handler")
		}
		registered[name] = handler
	}
	batched := make(map[string]func(context.Context, []Message) error, len(batches))
	for _, batch := range batches {
		if registered[batch.Kind] == nil || batch.Handle == nil || batched[batch.Kind] != nil {
			return nil, errors.New("invalid batched outbox handler")
		}
		batched[batch.Kind] = batch.Handle
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: 250 * time.Millisecond})
	if err != nil {
		return nil, fmt.Errorf("open durable outbox: %w", err)
	}
	j := &Journal{db: db, handlers: registered, batched: batched, timeout: timeout, writes: make(chan submission, min(128, maxPending)),
		stopped: make(chan struct{}), wake: make(chan struct{}, 1), changed: make(chan struct{}),
		pending: make(map[uint64]entry), byKey: make(map[string]uint64), scopes: make(map[string]int),
		stats: Stats{MaxPending: maxPending}}
	err = db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bucket)
		if err != nil {
			return err
		}
		j.latest = b.Sequence()
		return b.ForEach(func(k, v []byte) error {
			var m Message
			if len(k) != 8 || json.Unmarshal(v, &m) != nil || m.Kind == "" || m.Key == "" || m.Version == 0 {
				return errors.New("invalid durable outbox record")
			}
			seq := binary.BigEndian.Uint64(k)
			meta := describe(m, v)
			if _, exists := j.byKey[meta.identity]; exists {
				return errors.New("duplicate pending outbox key")
			}
			j.pending[seq], j.byKey[meta.identity] = meta, seq
			j.scopes[meta.scope]++
			return nil
		})
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	j.cancel = cancel
	j.wg.Add(2)
	go func() { defer j.wg.Done(); j.writeLoop() }()
	go func() { defer j.wg.Done(); j.deliverLoop(ctx) }()
	return j, nil
}

func describe(m Message, raw []byte) entry {
	return entry{identity: m.Kind + "\x00" + m.Key, scope: m.Scope, digest: sha256.Sum256(raw)}
}

// Submit returns success only after the local transaction is durable. Concurrent
// submissions already waiting on the writer share a commit without a batching timer.
func (j *Journal) Submit(ctx context.Context, m Message) error {
	if j.handlers[m.Kind] == nil || m.Key == "" || m.Version == 0 {
		return errors.New("invalid outbox message kind, key or version")
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	s := submission{ctx: ctx, meta: describe(m, data), data: data, done: make(chan error, 1)}
	j.life.RLock()
	defer j.life.RUnlock()
	if j.closed {
		return ErrClosed
	}
	select {
	case j.writes <- s:
		// Once started, a filesystem commit cannot be cancelled. Return its
		// definitive outcome so the caller knows what can be publicly acknowledged.
		return <-s.done
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (j *Journal) writeLoop() {
	for first := range j.writes {
		group := make([]submission, 1, 1+len(j.writes))
		group[0] = first
		for range cap(group) - 1 {
			group = append(group, <-j.writes)
		}
		j.write(group)
	}
}

func sequenceKey(seq uint64) []byte { return binary.BigEndian.AppendUint64(nil, seq) }

func (j *Journal) write(group []submission) {
	j.mu.Lock()
	defer j.mu.Unlock()
	results := make([]error, len(group))
	added := make(map[uint64]entry)
	addedKeys := make(map[string]uint64)
	err := j.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucket)
		for i, s := range group {
			if err := s.ctx.Err(); err != nil {
				results[i] = err
				continue
			}
			seq, found := j.byKey[s.meta.identity]
			stored := j.pending[seq]
			if !found {
				seq, found = addedKeys[s.meta.identity]
				stored = added[seq]
			}
			if found {
				if stored.digest != s.meta.digest {
					results[i] = ErrConflict
				}
				continue
			}
			if len(j.pending)+len(added) >= j.stats.MaxPending {
				results[i] = ErrFull
				continue
			}
			seq, err := b.NextSequence()
			if err != nil {
				return err
			}
			if err := b.Put(sequenceKey(seq), s.data); err != nil {
				return err
			}
			added[seq], addedKeys[s.meta.identity] = s.meta, seq
		}
		return nil
	})
	if err == nil {
		for seq, meta := range added {
			j.pending[seq], j.byKey[meta.identity] = meta, seq
			j.scopes[meta.scope]++
			j.latest = max(j.latest, seq)
		}
		if len(added) > 0 {
			select {
			case j.wake <- struct{}{}:
			default:
			}
		}
	}
	for i, s := range group {
		if results[i] == nil {
			results[i] = err
		}
		s.done <- results[i]
	}
}

func (j *Journal) Stats() Stats {
	j.mu.Lock()
	defer j.mu.Unlock()
	value := j.stats
	value.Pending = len(j.pending)
	return value
}

// PendingScope reports durable messages whose deliveries have yet to be
// acknowledged. A caller can use it to hold back a recovery boundary while
// live simulation continues.
func (j *Journal) PendingScope(scope string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.scopes[scope] != 0
}

// PendingKeys returns accepted keys of one kind that still await delivery.
func (j *Journal) PendingKeys(kind, scope string) []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	var keys []string
	if j.scopes[scope] != 0 {
		prefix := kind + "\x00"
		for _, meta := range j.pending {
			if meta.scope == scope {
				if key, found := strings.CutPrefix(meta.identity, prefix); found {
					keys = append(keys, key)
				}
			}
		}
	}
	return keys
}

// WaitScope waits for messages already accepted in scope. Subsequent submissions
// and messages in other scopes do not extend this barrier.
func (j *Journal) WaitScope(ctx context.Context, scope string) error {
	j.mu.Lock()
	watermark := j.latest
	for {
		found := false
		for seq, meta := range j.pending {
			if seq <= watermark && meta.scope == scope {
				found = true
				break
			}
		}
		changed := j.changed
		j.mu.Unlock()
		if !found {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-j.stopped:
			return ErrClosed
		case <-changed:
		}
		j.mu.Lock()
	}
}

func (j *Journal) Close() error {
	j.life.Lock()
	defer j.life.Unlock()
	if j.closed {
		return nil
	}
	j.closed = true
	close(j.stopped)
	close(j.writes)
	j.cancel()
	j.wg.Wait()
	return j.db.Close()
}

type delivery struct {
	seq     uint64
	message Message
	err     error
}

type scanWindow struct {
	after, end uint64
}

// Visit every record in a finite window before revisiting its beginning. Slow
// failures cannot monopolize the first batch, and continuous arrivals cannot
// indefinitely postpone retries at the head of the queue.
func (j *Journal) ready(retry map[uint64]time.Time, window *scanWindow) ([]delivery, time.Duration, error) {
	now := time.Now()
	delay := time.Minute
	var group []delivery
	err := j.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bucket).Cursor()
		if window.end == 0 {
			last, _ := c.Last()
			if last == nil {
				return nil
			}
			window.end = binary.BigEndian.Uint64(last)
		}
		start := window.after
		k, v := c.Seek(sequenceKey(start))
		if k != nil && binary.BigEndian.Uint64(k) == start {
			k, v = c.Next()
		}
		for ; k != nil && binary.BigEndian.Uint64(k) <= window.end && len(group) < 16; k, v = c.Next() {
			seq := binary.BigEndian.Uint64(k)
			window.after = seq
			if t := retry[seq]; t.After(now) {
				delay = min(delay, t.Sub(now))
				continue
			}
			d := delivery{seq: seq}
			d.err = json.Unmarshal(v, &d.message)
			group = append(group, d)
		}
		if k == nil || binary.BigEndian.Uint64(k) > window.end {
			*window = scanWindow{}
			if start != 0 && len(group) == 0 {
				// The next full scan determines the earliest retry across the file.
				delay = 0
			}
		}
		return nil
	})
	return group, delay, err
}

func (j *Journal) report(err error) {
	j.mu.Lock()
	j.stats.LastError, j.stats.LastErrorAt = err.Error(), time.Now().UTC()
	j.mu.Unlock()
}

func (j *Journal) deliverLoop(ctx context.Context) {
	retry := make(map[uint64]time.Time)
	var window scanWindow
	for ctx.Err() == nil {
		group, delay, err := j.ready(retry, &window)
		if err != nil {
			j.report(err)
			delay = time.Second
		} else if len(group) > 0 {
			var committed []uint64
			for len(group) > 0 {
				if ctx.Err() != nil {
					return
				}
				n := 1
				for n < len(group) && group[n].message.Kind == group[0].message.Kind && group[n].err == nil && group[0].err == nil {
					n++
				}
				attempt := group[:n]
				group = group[n:]
				batched := j.deliverBatch(ctx, attempt)
				for _, d := range attempt {
					if ctx.Err() != nil {
						return
					}
					if !batched {
						if err := j.deliverOne(ctx, d); err != nil {
							if ctx.Err() != nil {
								return
							}
							j.report(fmt.Errorf("deliver durable message %d (%s): %w", d.seq, d.message.Kind, err))
							retry[d.seq] = time.Now().Add(time.Second)
							continue
						}
					}
					committed = append(committed, d.seq)
					delete(retry, d.seq)
				}
			}
			if len(committed) > 0 {
				if err := j.acknowledge(committed); err != nil {
					j.report(err)
					for _, seq := range committed {
						retry[seq] = time.Now().Add(time.Second)
					}
				}
			}
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
		case <-j.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

func (j *Journal) deliverBatch(ctx context.Context, group []delivery) bool {
	handler := j.batched[group[0].message.Kind]
	if len(group) < 2 || handler == nil {
		return false
	}
	messages := make([]Message, len(group))
	for i, d := range group {
		messages[i] = d.message
	}
	call, cancel := context.WithTimeout(ctx, j.timeout)
	defer cancel()
	return handler(call, messages) == nil
}

func (j *Journal) deliverOne(ctx context.Context, d delivery) error {
	if d.err != nil {
		return d.err
	}
	handler := j.handlers[d.message.Kind]
	if handler == nil {
		return fmt.Errorf("unregistered outbox message kind %q", d.message.Kind)
	}
	call, cancel := context.WithTimeout(ctx, j.timeout)
	defer cancel()
	return handler(call, d.message)
}

func (j *Journal) acknowledge(committed []uint64) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	err := j.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucket)
		for _, seq := range committed {
			if err := b.Delete(sequenceKey(seq)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, seq := range committed {
		meta := j.pending[seq]
		delete(j.byKey, meta.identity)
		delete(j.pending, seq)
		j.scopes[meta.scope]--
		if j.scopes[meta.scope] == 0 {
			delete(j.scopes, meta.scope)
		}
	}
	close(j.changed)
	j.changed = make(chan struct{})
	return nil
}
