package scoring

import (
	"errors"
	"testing"
)

func TestApplyOrdersWholeScorePairs(t *testing.T) {
	worse, applied, err := Apply(Descending, Best, Value{Score: 10, Secondary: 3}, Value{Score: 9, Secondary: 99}, true)
	if err != nil || applied || worse != (Value{Score: 10, Secondary: 3}) {
		t.Fatalf("worse pair = %+v, %t, %v", worse, applied, err)
	}
	tie, applied, err := Apply(Ascending, Best, worse, Value{Score: 10, Secondary: 2}, true)
	if err != nil || !applied || tie != (Value{Score: 10, Secondary: 2}) {
		t.Fatalf("improved ascending tie = %+v, %t, %v", tie, applied, err)
	}
	if _, _, err := Apply(Descending, Increment, Value{Secondary: MaxScore}, Value{Secondary: 1}, true); !errors.Is(err, ErrOverflow) {
		t.Fatalf("increment overflow = %v", err)
	}
	first, applied, err := Apply(Descending, Decrement, Value{Secondary: 8}, Value{Secondary: 1}, false)
	if err != nil || !applied || first != (Value{Secondary: -1}) {
		t.Fatalf("first decrement = %+v, %t, %v", first, applied, err)
	}
}
