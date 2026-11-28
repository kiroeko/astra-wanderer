package netcode

import (
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// RoomInspectionSource is a read-only snapshot of one committed tick. It
// exposes aggregate counts and only globally visible, unowned records.
type RoomInspectionSource struct {
	Tick                Tick
	ActorCount          int
	RecordCount         int
	RegionalRecordCount int
	records             []RoomRecord
}

// PublicRecord returns an independent copy. Owner-scoped, spatial and custom
// visibility-filtered records are unavailable to an inspection projector.
func (s RoomInspectionSource) PublicRecord(collection, id string) ([]byte, bool) {
	index, found := slices.BinarySearchFunc(s.records, RoomRecord{Collection: collection, ID: id}, compareRecordKey)
	if !found || s.records[index].Owner != 0 {
		return nil, false
	}
	return slices.Clone(s.records[index].Data), true
}

type RoomInspection struct {
	Epoch               uint64          `json:"epoch,string"`
	Tick                Tick            `json:"tick"`
	ActorCount          int             `json:"actor_count"`
	RecordCount         int             `json:"record_count"`
	RegionalRecordCount int             `json:"regional_record_count"`
	StateAvailable      bool            `json:"state_available"`
	State               json.RawMessage `json:"state,omitempty"`
	Truncated           []string        `json:"truncated,omitempty"`
}

// Inspect reads one committed frame. Ordinary summaries do not invoke the
// projector. Expanded projections are sanitized off the simulation goroutine.
func (r *Room) Inspect(includeState bool) (RoomInspection, error) {
	if r.Closed() {
		return RoomInspection{}, ErrRoomClosed
	}
	source := r.latest.inspectionSource(includeState && r.inspectState != nil && r.visibleRecord == nil)
	view := RoomInspection{Epoch: r.epoch, Tick: source.Tick, ActorCount: source.ActorCount, RecordCount: source.RecordCount,
		RegionalRecordCount: source.RegionalRecordCount, StateAvailable: r.inspectState != nil}
	if includeState && r.inspectState != nil {
		var err error
		view.State, view.Truncated, err = projectRoomInspection(r.inspectState, source)
		if err != nil {
			return RoomInspection{}, err
		}
	}
	if r.Closed() {
		return RoomInspection{}, ErrRoomClosed
	}
	return view, nil
}

func (h *historyBuffer) inspectionSource(records bool) RoomInspectionSource {
	h.mu.RLock()
	defer h.mu.RUnlock()
	current := h.frames[h.latest%Tick(len(h.frames))]
	source := RoomInspectionSource{Tick: h.latest, ActorCount: len(current.actors), RecordCount: len(current.records)}
	if h.regions != nil {
		source.RegionalRecordCount = len(h.regions.entries)
	}
	if records {
		// Frame slices are immutable even after leaving the rewind window.
		source.records = current.records
	}
	return source
}

const (
	maxInspectionStateBytes = 32 << 10
	maxInspectionPathBytes  = 8 << 10
	maxInspectionString     = 1024
	maxInspectionNodes      = 128
	maxInspectionChildren   = 64
	maxInspectionDepth      = 6
)

func projectRoomInspection(project func(RoomInspectionSource) (map[string]any, error), source RoomInspectionSource) (_ json.RawMessage, _ []string, err error) {
	operation := "project room inspection"
	defer recoverRoomPanic(&err, &operation, source.Tick)
	state, err := project(source)
	if err != nil {
		return nil, nil, err
	}
	builder := inspectionBuilder{remaining: maxInspectionNodes, paths: make(map[string]bool)}
	clean := builder.object(state, "", 0)
	encoded, err := json.Marshal(clean)
	if err != nil {
		return nil, nil, err
	}
	if len(encoded) > maxInspectionStateBytes {
		return json.RawMessage(`{}`), []string{""}, nil
	}
	return encoded, builder.truncated, nil
}

type inspectionBuilder struct {
	remaining int
	pathBytes int
	paths     map[string]bool
	truncated []string
}

var escapeInspectionPath = strings.NewReplacer("~", "~0", "/", "~1")

func (b *inspectionBuilder) omit(path string) {
	if b.paths[path] || b.paths[""] {
		return
	}
	b.pathBytes += len(path) + 3 // Paths use only pointer separators and ASCII keys.
	if path == "" || b.pathBytes > maxInspectionPathBytes {
		b.paths[""] = true
		b.truncated = []string{""}
		return
	}
	b.paths[path] = true
	b.truncated = append(b.truncated, path)
}

func (b *inspectionBuilder) object(value map[string]any, path string, depth int) map[string]any {
	clean := make(map[string]any)
	if len(value) > maxInspectionChildren {
		b.omit(path)
		return clean
	}
	for _, key := range slices.Sorted(maps.Keys(value)) {
		if b.remaining == 0 {
			b.omit(path)
			break
		}
		if !validInspectionKey(key) {
			b.omit(path)
			continue
		}
		clean[key] = b.value(value[key], path+"/"+escapeInspectionPath.Replace(key), depth+1)
	}
	return clean
}

func (b *inspectionBuilder) value(value any, path string, depth int) any {
	b.remaining--
	if depth > maxInspectionDepth {
		b.omit(path)
		return nil
	}
	switch typed := value.(type) {
	case nil, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return typed
	case float32:
		if !math.IsNaN(float64(typed)) && !math.IsInf(float64(typed), 0) {
			return typed
		}
	case float64:
		if !math.IsNaN(typed) && !math.IsInf(typed, 0) {
			return typed
		}
	case json.Number:
		if len(typed) <= 32 {
			if _, err := json.Marshal(typed); err == nil {
				return typed
			}
		}
	case string:
		if len(typed) <= maxInspectionString && utf8.ValidString(typed) && strings.IndexFunc(typed, unicode.IsControl) == -1 {
			return typed
		}
	case map[string]any:
		return b.object(typed, path, depth)
	case []any:
		count := min(len(typed), maxInspectionChildren, b.remaining)
		clean := make([]any, 0, count)
		for i := 0; i < count && b.remaining != 0; i++ {
			clean = append(clean, b.value(typed[i], path+"/"+strconv.Itoa(i), depth+1))
		}
		if len(clean) < len(typed) {
			b.omit(path)
		}
		return clean
	}
	b.omit(path)
	return nil
}

func validInspectionKey(key string) bool {
	if len(key) == 0 || len(key) > 64 {
		return false
	}
	for _, character := range key {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' ||
			strings.ContainsRune("-_.~/", character)) {
			return false
		}
	}
	return true
}
