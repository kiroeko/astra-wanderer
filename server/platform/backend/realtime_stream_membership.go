package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/streams"
)

type streamResume = streams.Resume
type streamSession = streams.Session

func (s *Store) joinRealtimeStream(ctx context.Context, stream string, user Identity, access [32]byte,
	status RealtimeStreamStatus, cursor streamResume) (streamSession, error) {
	session, err := streams.Join(ctx, s.db, stream, user, access, status, cursor)
	return session, streamError(err)
}

func (s *Store) renewRealtimeStream(ctx context.Context, lease streams.Lease) error {
	return streamError(streams.Renew(ctx, s.db, lease))
}

func (s *Store) changeRealtimeStreamMembership(ctx context.Context, stream, presence string, user Identity, access [32]byte,
	status *RealtimeStreamStatus) error {
	return streamError(streams.ChangeMembership(ctx, s.db, stream, presence, user, access, status))
}
