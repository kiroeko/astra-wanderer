package netcode

import (
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// PredictionStream identifies the input lane that supplied a local sequence.
type PredictionStream uint8

const (
	PredictionAction PredictionStream = 1
	PredictionStep   PredictionStream = 2
)

// PredictionOrigin ties a world output to a seat's accepted input and an
// output ordinal chosen by the world. It is scoped to the room epoch. Keep an
// actor's origin for its lifetime, and use a distinct ordinal per output when
// one input produces multiple actors or events.
type PredictionOrigin struct {
	Actor    ActorID
	Stream   PredictionStream
	Sequence uint64
	Ordinal  uint32
}

// PredictionOrigin identifies an output of this validated action.
func (c Command) PredictionOrigin(ordinal uint32) *PredictionOrigin {
	return &PredictionOrigin{Actor: c.Actor, Stream: PredictionAction, Sequence: c.Sequence, Ordinal: ordinal}
}

// PredictionOrigin identifies an output of this consumed fixed-step sample.
func (s StepInput) PredictionOrigin(ordinal uint32) *PredictionOrigin {
	return &PredictionOrigin{Actor: s.Actor, Stream: PredictionStep, Sequence: s.Sequence, Ordinal: ordinal}
}

func (p *PredictionOrigin) clone() *PredictionOrigin {
	if p == nil {
		return nil
	}
	copy := *p
	return &copy
}

func (p *PredictionOrigin) wire() *wire.PredictionOrigin {
	if p == nil {
		return nil
	}
	return &wire.PredictionOrigin{ActorId: uint32(p.Actor), Stream: wire.InputOriginStream(p.Stream),
		Sequence: p.Sequence, Ordinal: p.Ordinal}
}

// Only authored predictions need a set. Actors and events use separate sets.
type predictionOrigins map[PredictionOrigin]struct{}

func (seen *predictionOrigins) add(p *PredictionOrigin) error {
	if p.Actor == 0 || p.Sequence == 0 || p.Stream != PredictionAction && p.Stream != PredictionStep {
		return errors.New("invalid prediction origin")
	}
	if _, ok := (*seen)[*p]; ok {
		return errors.New("duplicate prediction origin")
	}
	if *seen == nil {
		*seen = make(predictionOrigins)
	}
	(*seen)[*p] = struct{}{}
	return nil
}

func (p *PredictionOrigin) actorWireBytes() int {
	return protowire.SizeTag(13) + protowire.SizeBytes(proto.Size(p.wire()))
}
