package netcode

import (
	"bufio"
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

// Replay rebuilds the world from tick zero, checks every recorded output and
// requires a complete recording. An observer may read each frame during its
// call. Its slices are owned by Replay and must not be modified.
func Replay(stream io.Reader, factory WorldFactory, observe func(Tick, Frame) error) (tick Tick, err error) {
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 4096), 8<<20)
	var header journalHeader
	if !scanner.Scan() {
		return 0, errors.Join(errors.New("missing replay header"), scanner.Err())
	}
	if err := json.Unmarshal(scanner.Bytes(), &header); err != nil {
		return 0, fmt.Errorf("read replay header: %w", err)
	}
	if header.Version != ProtocolVersion {
		return 0, errors.New("unsupported replay version")
	}
	if err := header.Config.validate(); err != nil {
		return 0, err
	}
	world, initial, err := prepareWorld(header.Config, header.Initial, factory)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, world.Close()) }()
	if header.Digest != frameDigest(initial) {
		return 0, errors.New("world differs from recording at tick 0")
	}
	if observe != nil {
		if err := observe(0, initial); err != nil {
			return 0, err
		}
	}
	history := newHistory(header.Config.RewindTicks, initial)
	for scanner.Scan() {
		var record journalRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			return tick, fmt.Errorf("read replay tick %d: %w", tick+1, err)
		}
		if record.End != nil {
			if *record.End != tick || record.Input != nil || record.Digest != "" || scanner.Scan() {
				return tick, errors.New("invalid replay footer")
			}
			return tick, scanner.Err()
		}
		if record.Input == nil || record.Input.Tick != tick+1 {
			return tick, errors.New("nonconsecutive replay tick")
		}
		input := *record.Input
		frame, err := world.Step(input, history)
		if err == nil {
			frame, err = normalizeFrame(frame, input, header.Config)
		}
		if err != nil {
			return tick, fmt.Errorf("replay tick %d: %w", input.Tick, err)
		}
		if record.Digest != frameDigest(frame) {
			return tick, fmt.Errorf("world differs from recording at tick %d", input.Tick)
		}
		tick = input.Tick
		history.append(tick, frame)
		if observe != nil {
			if err := observe(tick, frame); err != nil {
				return tick, err
			}
		}
	}
	return tick, errors.Join(errors.New("missing replay footer"), scanner.Err())
}
