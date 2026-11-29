package backend

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func recordOperatorChange[T any](ctx context.Context, s *Store, actor Identity, permission, requestKey, action, target, reason string,
	input any, change func(*sql.Tx) (T, error), guards ...func(*sql.Tx) error) (T, error) {
	return recordOperatorChangeWithFingerprint(ctx, s, actor, permission, requestKey, action, target, reason, input,
		nil, nil, change, guards...)
}

func recordOperatorChangeWithFingerprint[T any](ctx context.Context, s *Store, actor Identity, permission, requestKey, action, target, reason string,
	input any, fingerprint []byte, auditTarget func(T) string, change func(*sql.Tx) (T, error), guards ...func(*sql.Tx) error) (T, error) {
	value, err := staff.RecordChangeWithFingerprint(ctx, s.db, actor, permission, requestKey, action, target, reason,
		input, fingerprint, auditTarget, change, guards...)
	switch err {
	case staff.ErrInvalid:
		return value, ErrInvalid
	case staff.ErrConflict:
		return value, ErrConflict
	default:
		return value, err
	}
}

func validOperatorReason(reason string) bool { return staff.ValidReason(reason) }
