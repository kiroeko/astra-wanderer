package admission

import "context"

// AccessState is the current generation and login status of a seat request.
type AccessState struct {
	Generation int64
	Session    string
	Valid      bool // May be used for new grants.
	Revoked    bool // A durable request to close an existing seat.
	Suspended  bool
}

func (r Seats) AccessStates(ctx context.Context, members []Member) ([]AccessState, error) {
	states := make([]AccessState, len(members))
	if len(members) == 0 {
		return states, nil
	}
	accounts, sessions := make([]string, len(members)), make([]string, len(members))
	for i, member := range members {
		accounts[i] = member.Account
		if member.RoomAccess != nil {
			sessions[i] = member.RoomAccess.Session
		}
	}
	rows, err := r.db.QueryContext(ctx, `SELECT candidate.ordinal, COALESCE(a.room_access_generation, -1),
		(a.id IS NOT NULL AND a.deletion_requested_at IS NULL
			AND (candidate.session = '' OR (s.id IS NOT NULL AND s.revoked_at IS NULL))),
		COALESCE(s.room_access_revoked, FALSE), a.deletion_requested_at IS NOT NULL
		FROM unnest($1::varchar[], $2::varchar[]) WITH ORDINALITY AS candidate(account, session, ordinal)
		LEFT JOIN accounts a ON a.id = candidate.account
		LEFT JOIN auth_sessions s ON s.id = candidate.session AND s.account_id = a.id AND s.scope = 'game'`,
		accounts, sessions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ordinal int
		var state AccessState
		if err := rows.Scan(&ordinal, &state.Generation, &state.Valid, &state.Revoked, &state.Suspended); err != nil {
			return nil, err
		}
		state.Session = sessions[ordinal-1]
		states[ordinal-1] = state
	}
	return states, rows.Err()
}

func (r Seats) CheckAccess(ctx context.Context, members []Member) ([]AccessState, error) {
	states, err := r.AccessStates(ctx, members)
	if err != nil {
		return nil, err
	}
	for i, member := range members {
		state := states[i]
		if state.Generation < 0 || state.Suspended {
			return nil, ErrForbidden
		}
		if !state.Valid {
			return nil, ErrUnauthorized
		}
		if ref := member.RoomAccess; ref != nil && ref.Generation != nil && *ref.Generation != state.Generation {
			return nil, ErrForbidden
		}
	}
	return states, nil
}

// AllowsSession checks whether a grant may be used by this login.
func AllowsSession(bound, requested string) bool {
	return bound == "" || bound == requested
}
