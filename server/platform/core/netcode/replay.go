package netcode

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
)

type journalHeader struct {
	Version            int
	Config             RoomConfig
	Initial            []byte
	Digest             string
	Ruleset            string
	RegionGrid         *RecordGrid           `json:",omitempty"`
	Base               *checkpointSimulation `json:",omitempty"`
	BaseDigest         string                `json:",omitempty"`
	BufferedActorTicks uint32                `json:",omitempty"`
}

type journalRecord struct {
	Input              *TickInput             `json:",omitempty"`
	Digest             string                 `json:",omitempty"`
	ActionPolicies     []recordedActionPolicy `json:",omitempty"`
	ActionPolicyDigest string                 `json:",omitempty"`
	End                *Tick                  `json:",omitempty"`
}

type journalWriter struct {
	encoder *json.Encoder
	file    *os.File
	queue   chan recordedStep
	done    chan struct{}
	failure atomic.Pointer[error]
}

type recordedStep struct {
	input    TickInput
	frame    Frame
	policies []recordedActionPolicy
}

func newJournalWriter(room string, epoch uint64, options RoomOptions, frame Frame, base *checkpointSimulation, actorBufferTicks uint32) (*journalWriter, error) {
	queueSize := options.RecordQueueSize
	if queueSize < 0 || queueSize > 1024 || len(options.Ruleset) > 128 {
		return nil, errors.New("invalid recording options")
	}
	if (options.Record != nil || options.RecordDirectory != "") && options.Ruleset == "" {
		return nil, errors.New("recording requires a ruleset")
	}
	stream := options.Record
	var file *os.File
	if options.RecordDirectory != "" {
		if stream != nil || !validRoomName(room) {
			return nil, errors.New("room needs a valid name and one recording destination")
		}
		name := fmt.Sprintf("room-%s-%016x", room, epoch)
		if base != nil {
			name = fmt.Sprintf("%s-from-%d-%s", name, base.Tick, rand.Text())
		}
		path := filepath.Join(options.RecordDirectory, name+".jsonl")
		var err error
		file, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		stream = file
	}
	if stream == nil {
		return nil, nil
	}
	journal := &journalWriter{encoder: json.NewEncoder(stream), file: file}
	header := journalHeader{Version: ProtocolVersion, Config: options.Config, Initial: options.Initial,
		Digest: frameDigest(frame), Ruleset: options.Ruleset, RegionGrid: frame.RegionGrid, Base: base,
		BufferedActorTicks: actorBufferTicks}
	if base != nil {
		header.BaseDigest = checkpointDigest(base)
	}
	if err := journal.encode("write replay header", 0, header); err != nil {
		if file != nil {
			err = errors.Join(err, file.Close(), os.Remove(file.Name()))
		}
		return nil, fmt.Errorf("write replay header: %w", err)
	}
	if queueSize > 0 {
		journal.queue = make(chan recordedStep, queueSize)
		journal.done = make(chan struct{})
		go journal.writeQueued()
	}
	return journal, nil
}

func (w *journalWriter) append(input TickInput, frame Frame, policies []recordedActionPolicy) error {
	step := recordedStep{input, frame, policies}
	if w.queue == nil {
		return w.write(step)
	}
	if w.failure.Load() == nil {
		select {
		case w.queue <- step:
		default:
			err := fmt.Errorf("replay writer queue full at tick %d", input.Tick)
			w.failure.CompareAndSwap(nil, &err)
		}
	}
	return nil
}

func (w *journalWriter) writeQueued() {
	defer close(w.done)
	for item := range w.queue {
		if err := w.write(item); err != nil {
			w.failure.CompareAndSwap(nil, &err)
			return
		}
	}
}

func (w *journalWriter) write(step recordedStep) error {
	record := journalRecord{Input: &step.input, Digest: frameDigest(step.frame), ActionPolicies: step.policies}
	if len(step.policies) != 0 {
		record.ActionPolicyDigest = actionPolicyDigest(step.input, step.policies)
	}
	if err := w.encode("write replay tick", step.input.Tick, record); err != nil {
		return fmt.Errorf("record tick %d: %w", step.input.Tick, err)
	}
	return nil
}

func (w *journalWriter) encode(operation string, tick Tick, value any) (err error) {
	defer recoverRoomPanic(&err, &operation, tick)
	return w.encoder.Encode(value)
}

func (w *journalWriter) finish(tick Tick) error {
	w.drain()
	if failure := w.failure.Load(); failure != nil {
		return *failure
	}
	if err := w.encode("write replay footer", tick, journalRecord{End: &tick}); err != nil {
		return fmt.Errorf("finish replay: %w", err)
	}
	return nil
}

func (w *journalWriter) drain() {
	if w.queue != nil {
		close(w.queue)
		<-w.done
	}
}

func frameDigest(frame Frame) string {
	// Frame consists of normalized slices and scalar values.
	data, err := json.Marshal(frame)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func checkpointDigest(snapshot *checkpointSimulation) string {
	data, err := json.Marshal(snapshot)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type ReplayReport struct {
	FirstTick Tick
	LastTick  Tick
	Complete  bool
}

// ReplayDivergence identifies the first output that differs from the recording.
type ReplayDivergence struct {
	Tick     Tick
	Expected string
	Actual   string
}

func (d *ReplayDivergence) Error() string {
	return fmt.Sprintf("world differs from recording at tick %d: expected %s, got %s", d.Tick, d.Expected, d.Actual)
}

type replayCursor struct {
	scanner         *bufio.Scanner
	header          journalHeader
	world           World
	history         *historyBuffer
	frame           Frame
	tick            Tick
	offset          int64 // first byte after the current verified record
	terminationTick Tick
}

type replayResolver func(journalHeader) (WorldFactory, error)

func replayScanner(stream io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(stream)
	// A resumed header includes a checkpoint projection in addition to the
	// original map, which JSON encodes as base64.
	scanner.Buffer(make([]byte, 4096), (MaxInitialBytes+2)/3*4+MaxRoomCheckpointBytes+(1<<20))
	scanner.Split(splitJournalLine)
	return scanner
}

func openReplay(stream io.Reader, resolve replayResolver) (*replayCursor, error) {
	scanner := replayScanner(stream)
	if !scanner.Scan() {
		return nil, errors.Join(errors.New("missing replay header"), scanner.Err())
	}
	var header journalHeader
	if err := json.Unmarshal(scanner.Bytes(), &header); err != nil {
		return nil, fmt.Errorf("read replay header: %w", err)
	}
	if header.Version != ProtocolVersion {
		return nil, errors.New("unsupported replay version")
	}
	if header.Ruleset == "" || len(header.Ruleset) > 128 {
		return nil, errors.New("recording requires a ruleset of 1 to 128 bytes")
	}
	if err := header.Config.validate(); err != nil {
		return nil, err
	}
	if header.BufferedActorTicks > actionBufferTicks(maxActionBufferTime, header.Config.TicksPerSecond) {
		return nil, errors.New("invalid replay buffered actor history")
	}
	factory, err := resolve(header)
	if err != nil {
		return nil, err
	}
	world, initial, err := prepareWorld(header.Config, header.Initial, factory)
	if err != nil {
		return nil, err
	}
	start := Tick(0)
	history := newHistory(header.Config.RewindTicks, initial)
	history.bufferedActors = make([]bufferedActorFrame, header.BufferedActorTicks)
	if header.Base != nil {
		if checkpointDigest(header.Base) != header.BaseDigest {
			return nil, errors.Join(errors.New("replay checkpoint digest differs from the header"), world.Close())
		}
		stateful, supported := world.(ReplayCheckpointWorld)
		if !supported {
			return nil, errors.Join(ErrRoomRecoveryUnsupported, world.Close())
		}
		start = header.Base.Tick
		history, initial, err = header.Base.restore(stateful, header.Config, initial.RegionGrid, nil, header.BufferedActorTicks)
		if err != nil {
			return nil, errors.Join(err, world.Close())
		}
	} else if header.BaseDigest != "" {
		return nil, errors.Join(errors.New("replay header digest requires a checkpoint"), world.Close())
	}
	if actual := frameDigest(initial); header.Digest != actual {
		return nil, errors.Join(&ReplayDivergence{Tick: start, Expected: header.Digest, Actual: actual}, world.Close())
	}
	if (header.RegionGrid == nil) != (initial.RegionGrid == nil) || header.RegionGrid != nil && *header.RegionGrid != *initial.RegionGrid {
		return nil, errors.Join(errors.New("replay header regional grid differs from the initial frame"), world.Close())
	}
	return &replayCursor{scanner: scanner, header: header, world: world, frame: initial, tick: start,
		history: history, offset: int64(len(scanner.Bytes()))}, nil
}

// Replay rebuilds the world from the recording's first tick, checks every recorded output and
// requires a complete recording. An observer may read each frame during its
// call. Its slices are owned by Replay and must not be modified.
func Replay(stream io.Reader, factory WorldFactory, observe func(Tick, Frame) error) (Tick, error) {
	report, err := replayWithFactory(stream, factory, observe, false)
	return report.LastTick, err
}

// ReplayPrefix also accepts a missing footer or a partially written last line.
// Complete is true only when the footer was verified. A gap, corrupt record or
// simulation divergence remains an error and LastTick is the verified boundary.
func ReplayPrefix(stream io.Reader, factory WorldFactory, observe func(Tick, Frame) error) (ReplayReport, error) {
	return replayWithFactory(stream, factory, observe, true)
}

func replayWithFactory(stream io.Reader, factory WorldFactory, observe func(Tick, Frame) error, allowPrefix bool) (ReplayReport, error) {
	return replayResolved(stream, func(journalHeader) (WorldFactory, error) { return factory, nil }, observe, allowPrefix)
}

func replayResolved(stream io.Reader, resolve replayResolver, observe func(Tick, Frame) error, allowPrefix bool) (report ReplayReport, err error) {
	cursor, err := openReplay(stream, resolve)
	if err != nil {
		return report, err
	}
	defer func() { err = errors.Join(err, cursor.world.Close()) }()
	visit := func(c *replayCursor) error {
		if observe != nil {
			return observe(c.tick, c.frame)
		}
		return nil
	}
	return cursor.walk(allowPrefix, nil, visit)
}

func (c *replayCursor) walk(allowPrefix bool, through *Tick, visit func(*replayCursor) error) (ReplayReport, error) {
	report := ReplayReport{FirstTick: c.tick, LastTick: c.tick}
	for {
		if err := visit(c); err != nil {
			return report, err
		}
		if through != nil && c.tick == *through {
			return report, nil
		}
		if !c.scanner.Scan() {
			if err := c.scanner.Err(); err != nil {
				return report, err
			}
			if allowPrefix {
				return report, nil
			}
			return report, errors.New("missing replay footer")
		}
		line := c.scanner.Bytes()
		next := c.tick + 1
		var record journalRecord
		if err := json.Unmarshal(line, &record); err != nil {
			if allowPrefix && c.scanner.Err() == nil && isPartialJournalLine(line) {
				return report, nil
			}
			return report, fmt.Errorf("read replay tick %d: %w", next, err)
		}
		if record.End != nil {
			if through != nil || *record.End != c.tick || record.Input != nil || record.Digest != "" ||
				len(record.ActionPolicies) != 0 || record.ActionPolicyDigest != "" || c.scanner.Scan() {
				return report, errors.New("invalid replay footer")
			}
			report.Complete = c.scanner.Err() == nil
			return report, c.scanner.Err()
		}
		if record.Input == nil || record.Input.Tick != next {
			return report, fmt.Errorf("nonconsecutive replay tick: expected %d", next)
		}
		input := *record.Input
		if err := validateRecordedWorldKicks(c.frame, input); err != nil {
			return report, err
		}
		if c.terminationTick != 0 && input.Tick > c.terminationTick {
			return report, fmt.Errorf("replay tick %d after room termination deadline: %w", next, ErrInvalidRoomTermination)
		}
		if input.Termination != nil {
			if c.terminationTick != 0 || !validRecordedTermination(input, c.header.Config.TicksPerSecond) {
				return report, fmt.Errorf("replay tick %d: %w", next, ErrInvalidRoomTermination)
			}
			c.terminationTick = input.Termination.DeadlineTick
		}
		if err := validateRecordedSignals(input.Signals); err != nil {
			return report, fmt.Errorf("replay tick %d: %w", next, err)
		}
		if n := len(input.InitialWorldData); n > maxInitialWorldDataBytes || n > 0 && input.Tick != 1 {
			return report, fmt.Errorf("replay tick %d: %w", next, ErrInvalidWorldState)
		}
		if err := validateRecordedPolicies(input, record.ActionPolicies, record.ActionPolicyDigest); err != nil {
			return report, fmt.Errorf("replay tick %d: %w", next, err)
		}
		frame, err := c.world.Step(input, c.history)
		if err == nil {
			frame, err = normalizeFrame(frame, input, c.header.Config)
		}
		if err == nil {
			err = c.history.regions.validate(frame)
		}
		if err != nil {
			return report, fmt.Errorf("replay tick %d: %w", next, err)
		}
		if actual := frameDigest(frame); record.Digest != actual {
			return report, &ReplayDivergence{Tick: next, Expected: record.Digest, Actual: actual}
		}
		c.frame, c.tick = frame, next
		c.history.append(next, frame)
		c.offset += int64(len(line))
		report.LastTick = next
	}
}

func splitJournalLine(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i+1], nil
	}
	if atEOF && len(data) != 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func isPartialJournalLine(line []byte) bool {
	var value json.RawMessage
	return line[len(line)-1] != '\n' &&
		errors.Is(json.NewDecoder(bytes.NewReader(line)).Decode(&value), io.ErrUnexpectedEOF)
}
