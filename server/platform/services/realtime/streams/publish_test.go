package streams

import (
	"crypto/rand"
	"errors"
	"testing"
)

func TestPublishChecksNoOpAndInputBeforeDatabase(t *testing.T) {
	if err := Publish(t.Context(), nil, rand.Text(), "preview", nil, false, Latest, []string{}); err != nil {
		t.Fatalf("empty explicit audience should skip the database: %v", err)
	}
	if err := Publish(t.Context(), nil, rand.Text(), "preview", []byte{255}, false, Latest, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid text should be rejected before the database: %v", err)
	}
}
