package netcode

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
)

// ReplayRulesets maps stable gameplay rule identifiers to their compiled implementations.
type ReplayRulesets map[string]WorldFactory

func (rules ReplayRulesets) resolve(header journalHeader) (WorldFactory, error) {
	factory := rules[header.Ruleset]
	if factory == nil {
		return nil, fmt.Errorf("unknown replay ruleset %q", header.Ruleset)
	}
	return factory, nil
}

// Verify selects a world factory from the recorded ruleset and checks all frames.
func (rules ReplayRulesets) Verify(stream io.Reader, observe func(Tick, Frame) error, allowPrefix bool) (ReplayReport, error) {
	return replayResolved(stream, rules.resolve, observe, allowPrefix)
}

// ReplayCheckpointWorld saves and restores the complete private state needed for
// the next Step. The library saves the authoritative rewind history separately.
// In a room that enables authority checkpoints, InitialFrame after a restore
// returns the actors, global records and complete published regional seed at the
// saved tick. Any pending publication belongs to the world's private state.
type ReplayCheckpointWorld interface {
	World
	SaveReplayState() ([]byte, error)
	RestoreReplayState([]byte) error
}

type replayCheckpoint struct {
	tick    Tick
	offset  int64
	state   []byte
	frame   Frame
	history *historyBuffer
}

// ReplayIndex holds verified checkpoints and their offsets for one immutable journal.
// The caller keeps the ReaderAt open until all range reads finish. Each ReadRange
// creates its own world, allowing independent clients to scrub the same recording.
type ReplayIndex struct {
	source  io.ReaderAt
	size    int64
	header  journalHeader
	factory WorldFactory
	points  []replayCheckpoint
	last    Tick
}

func (index *ReplayIndex) LastTick() Tick  { return index.last }
func (index *ReplayIndex) Ruleset() string { return index.header.Ruleset }

// BuildReplayIndex verifies the entire journal once. interval controls both the
// maximum seek distance and memory retained for states and rewind histories.
func BuildReplayIndex(source io.ReaderAt, size int64, rules ReplayRulesets, interval Tick) (_ *ReplayIndex, err error) {
	if source == nil || size < 1 || interval == 0 {
		return nil, errors.New("a seekable journal and positive checkpoint interval are required")
	}
	c, err := openReplay(io.NewSectionReader(source, 0, size), rules.resolve)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, c.world.Close()) }()
	world, ok := c.world.(ReplayCheckpointWorld)
	if !ok {
		return nil, fmt.Errorf("ruleset %q does not implement replay checkpoints", c.header.Ruleset)
	}
	index := &ReplayIndex{source: source, size: size, header: c.header, factory: rules[c.header.Ruleset]}
	report, err := c.walk(false, nil, func(current *replayCursor) error {
		if len(index.points) != 0 && current.tick%interval != 0 {
			return nil
		}
		state, err := world.SaveReplayState()
		if err != nil {
			return fmt.Errorf("save replay checkpoint at tick %d: %w", current.tick, err)
		}
		index.points = append(index.points, replayCheckpoint{tick: current.tick, offset: current.offset, state: slices.Clone(state), frame: current.frame, history: current.history.fork()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	index.last = report.LastTick
	return index, nil
}

// Normalized history frames are immutable and may share their payloads.
// Each seek must own its own ring so that stepping cannot overwrite a checkpoint.
func (h *historyBuffer) fork() *historyBuffer {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return &historyBuffer{latest: h.latest, frames: slices.Clone(h.frames), regions: h.regions.fork(),
		bufferedActors: slices.Clone(h.bufferedActors)}
}

// ReadRange restores the closest checkpoint at or before first. It verifies all
// following steps through last, including hidden warmup steps before first.
// The observer receives the inclusive range and must treat frames as read-only.
func (index *ReplayIndex) ReadRange(first, last Tick, observe func(Tick, Frame) error) (err error) {
	if first < index.points[0].tick || first > last || last > index.last {
		return errors.New("replay range outside recording")
	}
	position := sort.Search(len(index.points), func(i int) bool { return index.points[i].tick > first }) - 1
	point := index.points[position]
	world, initial, err := prepareWorld(index.header.Config, index.header.Initial, index.factory)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, world.Close()) }()
	if actual := frameDigest(initial); index.header.Base == nil && actual != index.header.Digest {
		return &ReplayDivergence{Tick: 0, Expected: index.header.Digest, Actual: actual}
	}
	checkpointWorld, ok := world.(ReplayCheckpointWorld)
	if !ok {
		return errors.New("world factory lost checkpoint support")
	}
	if err := checkpointWorld.RestoreReplayState(slices.Clone(point.state)); err != nil {
		return fmt.Errorf("restore replay checkpoint at tick %d: %w", point.tick, err)
	}
	reader := io.NewSectionReader(index.source, point.offset, index.size-point.offset)
	cursor := replayCursor{scanner: replayScanner(reader), header: index.header, world: world, history: point.history.fork(), frame: point.frame, tick: point.tick, offset: point.offset}
	_, err = cursor.walk(false, &last, func(c *replayCursor) error {
		if observe != nil && c.tick >= first {
			return observe(c.tick, c.frame)
		}
		return nil
	})
	return err
}
