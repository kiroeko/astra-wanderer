package netcode

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestRegionUpdateQueueKeepsDeferredRootsWholeAndFair(t *testing.T) {
	var queue RegionUpdateQueue
	queue.Schedule("first", false)
	queue.Schedule("large", false)
	queue.Schedule("departed", false)
	queue.Schedule("departed", true)
	queue.Schedule("first", false) // Same lane retains its original turn.
	size := map[string]int{"departed": 1, "first": 3, "large": 4, "later": 1}
	var committed []string
	prepare := func(key string, remove bool) (RegionUpdate, error) {
		var changes []RegionChange
		for i := range size[key] {
			changes = append(changes, RegionChange{Record: RoomRecord{Collection: "fixture", ID: fmt.Sprintf("%s.%d", key, i)}, Remove: remove})
		}
		return RegionUpdate{Changes: changes, Commit: func() { committed = append(committed, key) }}, nil
	}
	limit := RegionUpdateCost{Records: 4, Bytes: 256}
	got, err := queue.Flush(limit, prepare)
	if err != nil || len(got) != 4 || !got[0].Remove || !slices.Equal(committed, []string{"departed", "first"}) {
		t.Fatalf("initial regional flush = %+v, commits %v: %v", got, committed, err)
	}
	queue.Schedule("later", false)
	got, err = queue.Flush(limit, prepare)
	if err != nil || len(got) != 4 || !slices.Equal(committed, []string{"departed", "first", "large"}) {
		t.Fatalf("deferred regional flush = %+v, commits %v: %v", got, committed, err)
	}
	got, err = queue.Flush(limit, prepare)
	if err != nil || len(got) != 1 || !slices.Equal(committed, []string{"departed", "first", "large", "later"}) {
		t.Fatalf("last regional flush = %+v, commits %v: %v", got, committed, err)
	}
}

func TestRegionUpdateQueueChargesBytesBeforeCommittingAnyRoot(t *testing.T) {
	var queue RegionUpdateQueue
	queue.Schedule("a", false)
	queue.Schedule("b", false)
	commits := 0
	wantErr := errors.New("invalid graph")
	prepare := func(key string, remove bool) (RegionUpdate, error) {
		if key == "b" {
			return RegionUpdate{}, wantErr
		}
		return RegionUpdate{Changes: []RegionChange{{Record: RoomRecord{
			Collection: "fixture", ID: key, Data: make([]byte, 100),
		}}}, Commit: func() { commits++ }}, nil
	}
	if changes, err := queue.Flush(RegionUpdateCost{Records: 8, Bytes: 200}, prepare); !errors.Is(err, wantErr) || len(changes) != 0 || commits != 0 {
		t.Fatalf("graph from a rejected batch was committed: %+v, %d, %v", changes, commits, err)
	}
	queue.Cancel("b")
	if changes, err := queue.Flush(RegionUpdateCost{Records: 8, Bytes: 30}, prepare); err == nil || len(changes) != 0 || commits != 0 {
		t.Fatalf("oversized regional batch was committed: %+v, %d, %v", changes, commits, err)
	}
	if changes, err := queue.Flush(RegionUpdateCost{Records: 8, Bytes: 200}, prepare); err != nil || len(changes) != 1 || commits != 1 {
		t.Fatalf("uncommitted root was lost after a failed flush: %+v, %d, %v", changes, commits, err)
	}
}
