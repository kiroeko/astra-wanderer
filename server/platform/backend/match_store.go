package backend

import (
	"context"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func (m *Matchmaker) queue() matchmaking.Repository {
	return matchmaking.New(m.store.db)
}

// coordinate holds the shared admission gate during cross-domain decisions.
func (m *Matchmaker) coordinate(ctx context.Context, waitSeconds int, work func() error) error {
	return matchError(m.queue().Gate(ctx, matchmaking.GlobalGate, time.Duration(waitSeconds)*time.Second, func() error { return matchError(work()) }))
}

func (m *Matchmaker) complete(ctx context.Context, tickets []*matchmaking.Ticket, grants []admission.Grant) error {
	waits, err := m.queue().Complete(ctx, tickets, grants)
	if err == nil && len(waits) != 0 {
		m.queueStats.observeWait(tickets[0].Data.Request.Mode, waits)
	}
	return matchError(err)
}

func matchError(err error) error {
	switch err {
	case matchmaking.ErrInvalid:
		return ErrInvalid
	case matchmaking.ErrConflict:
		return ErrConflict
	case matchmaking.ErrBusy:
		return netcode.ErrRoomBusy
	}
	return err
}
