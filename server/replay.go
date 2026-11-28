package netcode

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

type journalHeader struct {
	Version int
	Config  RoomConfig
	Initial []byte
	Digest  string
}

type journalRecord struct {
	Input  *TickInput `json:",omitempty"`
	Digest string     `json:",omitempty"`
	End    *Tick      `json:",omitempty"`
}

type journalWriter struct {
	encoder *json.Encoder
}

func newJournalWriter(stream io.Writer, config RoomConfig, initial []byte, frame Frame) (*journalWriter, error) {
	if stream == nil {
		return nil, nil
	}
	journal := &journalWriter{encoder: json.NewEncoder(stream)}
	if err := journal.encoder.Encode(journalHeader{
		Version: ProtocolVersion, Config: config, Initial: initial, Digest: frameDigest(frame),
	}); err != nil {
		return nil, fmt.Errorf("write replay header: %w", err)
	}
	return journal, nil
}

func (w *journalWriter) append(input TickInput, frame Frame) error {
	if err := w.encoder.Encode(journalRecord{Input: &input, Digest: frameDigest(frame)}); err != nil {
		return fmt.Errorf("record tick %d: %w", input.Tick, err)
	}
	return nil
}

func (w *journalWriter) finish(tick Tick) error {
	if err := w.encoder.Encode(journalRecord{End: &tick}); err != nil {
		return fmt.Errorf("finish replay: %w", err)
	}
	return nil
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

type ReplayReport struct {
	LastTick Tick
	Complete bool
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

// Replay rebuilds the world from tick zero, checks every recorded output and
// requires a complete recording. An observer may read each frame during its
// call. Its slices are owned by Replay and must not be modified.
func Replay(stream io.Reader, factory WorldFactory, observe func(Tick, Frame) error) (Tick, error) {
	report, err := replay(stream, factory, observe, false)
	return report.LastTick, err
}

// ReplayPrefix also accepts a missing footer or a partially written last line.
// Complete is true only when the footer was verified. A gap, corrupt record or
// simulation divergence remains an error and LastTick is the verified boundary.
func ReplayPrefix(stream io.Reader, factory WorldFactory, observe func(Tick, Frame) error) (ReplayReport, error) {
	return replay(stream, factory, observe, true)
}

func replay(stream io.Reader, factory WorldFactory, observe func(Tick, Frame) error, allowPrefix bool) (report ReplayReport, err error) {
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 4096), 8<<20)
	scanner.Split(splitJournalLine)
	var header journalHeader
	if !scanner.Scan() {
		return report, errors.Join(errors.New("missing replay header"), scanner.Err())
	}
	if err := json.Unmarshal(scanner.Bytes(), &header); err != nil {
		return report, fmt.Errorf("read replay header: %w", err)
	}
	if header.Version != ProtocolVersion {
		return report, errors.New("unsupported replay version")
	}
	if err := header.Config.validate(); err != nil {
		return report, err
	}
	world, initial, err := prepareWorld(header.Config, header.Initial, factory)
	if err != nil {
		return report, err
	}
	defer func() { err = errors.Join(err, world.Close()) }()
	if actual := frameDigest(initial); header.Digest != actual {
		return report, &ReplayDivergence{Tick: 0, Expected: header.Digest, Actual: actual}
	}
	if observe != nil {
		if err := observe(0, initial); err != nil {
			return report, err
		}
	}
	history := newHistory(header.Config.RewindTicks, initial)
	for scanner.Scan() {
		line := scanner.Bytes()
		next := report.LastTick + 1
		var record journalRecord
		if err := json.Unmarshal(line, &record); err != nil {
			if allowPrefix && scanner.Err() == nil && isPartialJournalLine(line) {
				return report, nil
			}
			return report, fmt.Errorf("read replay tick %d: %w", next, err)
		}
		if record.End != nil {
			if *record.End != report.LastTick || record.Input != nil || record.Digest != "" || scanner.Scan() {
				return report, errors.New("invalid replay footer")
			}
			report.Complete = scanner.Err() == nil
			return report, scanner.Err()
		}
		if record.Input == nil || record.Input.Tick != next {
			return report, fmt.Errorf("nonconsecutive replay tick: expected %d", next)
		}
		input := *record.Input
		frame, err := world.Step(input, history)
		if err == nil {
			frame, err = normalizeFrame(frame, input, header.Config)
		}
		if err != nil {
			return report, fmt.Errorf("replay tick %d: %w", input.Tick, err)
		}
		if actual := frameDigest(frame); record.Digest != actual {
			return report, &ReplayDivergence{Tick: input.Tick, Expected: record.Digest, Actual: actual}
		}
		report.LastTick = input.Tick
		history.append(report.LastTick, frame)
		if observe != nil {
			if err := observe(report.LastTick, frame); err != nil {
				return report, err
			}
		}
	}
	if !allowPrefix && scanner.Err() == nil {
		return report, errors.New("missing replay footer")
	}
	return report, scanner.Err()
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
