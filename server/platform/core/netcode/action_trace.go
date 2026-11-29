package netcode

import (
	"encoding/json"
	"errors"
	"os"
	"sync"
	"sync/atomic"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

const (
	actionTraceQueue = 4096
	actionTraceLimit = 65536
)

// ActionTrace is an opt-in diagnostic recorder. The room and transport loops
// can submit records concurrently and never wait for disk or for queue space.
type ActionTrace struct {
	now    func() int64
	host   string
	events chan actionTraceLine
	done   chan struct{}
	close  sync.Once
	full   atomic.Bool
	lost   atomic.Uint64
	err    error // Written by the file worker, read after done closes.
}

type actionTraceLine struct {
	Side     string          `json:"side"`
	Stage    string          `json:"stage"`
	Host     string          `json:"host,omitempty"`
	Room     string          `json:"room"`
	Epoch    uint64          `json:"epoch,string"`
	Actor    ActorID         `json:"actor"`
	Sequence uint64          `json:"sequence,string"`
	TimeNS   int64           `json:"time_ns,string"`
	Tick     Tick            `json:"tick,string,omitempty"`
	Kind     uint32          `json:"kind,omitempty"`
	Code     wire.ResultCode `json:"code,omitempty"`
}

// OpenActionTrace creates a new private JSONL file. Stop the Server before
// closing the trace so all room and transport samples can be drained.
func OpenActionTrace(path, host string) (*ActionTrace, error) {
	clock, err := newActionTraceClock()
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	trace := &ActionTrace{now: clock, host: host, events: make(chan actionTraceLine, actionTraceQueue), done: make(chan struct{})}
	go trace.write(file)
	return trace, nil
}

func (t *ActionTrace) Close() error {
	if t == nil {
		return nil
	}
	t.close.Do(func() { close(t.events) })
	<-t.done
	return t.err
}

func (t *ActionTrace) write(file *os.File) {
	defer close(t.done)
	encoder := json.NewEncoder(file)
	written := 0
	for record := range t.events {
		if t.err != nil || written == actionTraceLimit {
			t.lost.Add(1)
			continue
		}
		if t.err = encoder.Encode(record); t.err == nil {
			written++
		} else {
			t.lost.Add(1)
		}
		if t.err != nil || written == actionTraceLimit {
			t.full.Store(true)
		}
	}
	if t.err == nil {
		t.err = encoder.Encode(struct {
			Side    string `json:"side"`
			Stage   string `json:"stage"`
			Written int    `json:"written"`
			Lost    uint64 `json:"lost"`
		}{"server", "summary", written, t.lost.Load()})
	}
	t.err = errors.Join(t.err, file.Close())
}

func (r *Room) traceAction(stage string, actor ActorID, sequence uint64, tick Tick, kind uint32, code wire.ResultCode, at int64) {
	t := r.actionTrace
	if t == nil || actor == 0 || sequence == 0 {
		return
	}
	if at < 0 || t.full.Load() {
		t.lost.Add(1)
		return
	}
	record := actionTraceLine{Side: "server", Stage: stage, Host: t.host, Room: r.name, Epoch: r.epoch,
		Actor: actor, Sequence: sequence, Tick: tick, Kind: kind, Code: code, TimeNS: at}
	select {
	case t.events <- record:
	default:
		t.lost.Add(1)
	}
}

// Keeping the ordinary send queues unchanged keeps trace-only metadata off
// the hot path when diagnostics are disabled. Decode only accepted controls.
func (p *peer) traceAcceptedControl(data []byte) {
	if p.room == nil || p.room.actionTrace == nil {
		return
	}
	at := p.room.actionTrace.now()
	var packet wire.Packet
	if proto.Unmarshal(data, &packet) == nil && packet.GetResult() != nil {
		result := packet.GetResult()
		p.room.traceAction("receipt_transport_accepted", ActorID(p.traceActor.Load()), result.Sequence,
			Tick(result.Tick), 0, result.Code, at)
	}
}
