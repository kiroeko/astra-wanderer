package netcode

import (
	"encoding/json"
	"errors"
	"io"
	"os"
)

// ReplayViews provides random access to verified, visible outputs of any World.
// Frame payloads live in a temporary file. Only file offsets remain in memory.
// This cache does not grant a caller a mutable simulation at a selected tick.
type ReplayViews struct {
	file    *os.File
	offsets []int64
	report  ReplayReport
}

func BuildReplayViews(journal io.Reader, rules ReplayRulesets, directory string, allowPrefix bool) (*ReplayViews, error) {
	file, err := os.CreateTemp(directory, "astra-replay-views-*")
	if err != nil {
		return nil, err
	}
	cache := &ReplayViews{file: file, offsets: []int64{0}}
	cache.report, err = rules.Verify(journal, func(_ Tick, frame Frame) error {
		data, err := json.Marshal(frame)
		if err != nil {
			return err
		}
		n, err := file.Write(data)
		if err != nil {
			return err
		}
		cache.offsets = append(cache.offsets, cache.offsets[len(cache.offsets)-1]+int64(n))
		return nil
	}, allowPrefix)
	if err != nil {
		return nil, errors.Join(err, cache.Close())
	}
	return cache, nil
}

func (v *ReplayViews) Report() ReplayReport { return v.report }

func (v *ReplayViews) FrameAt(tick Tick) (Frame, error) {
	if tick < v.report.FirstTick || tick > v.report.LastTick {
		return Frame{}, errors.New("tick outside verified recording")
	}
	offset := tick - v.report.FirstTick
	begin, end := v.offsets[offset], v.offsets[offset+1]
	var frame Frame
	err := json.NewDecoder(io.NewSectionReader(v.file, begin, end-begin)).Decode(&frame)
	return frame, err
}

func (v *ReplayViews) Close() error {
	return errors.Join(v.file.Close(), os.Remove(v.file.Name()))
}
