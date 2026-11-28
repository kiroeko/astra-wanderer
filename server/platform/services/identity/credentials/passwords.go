// Package credentials implements password records and opaque bearer tokens.
package credentials

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"runtime"

	"golang.org/x/crypto/argon2"
)

const (
	passwordFormat = 1
	passwordSalt   = 16
	passwordDigest = 32
	RecordSize     = 1 + passwordSalt + passwordDigest
)

// Passwords bounds the concurrent memory use of password derivations.
type Passwords struct{ slots chan struct{} }

func NewPasswords() *Passwords {
	return &Passwords{slots: make(chan struct{}, min(4, runtime.GOMAXPROCS(0)))}
}

func ValidPassword(password string) bool { return len(password) >= 12 && len(password) <= 256 }

func (p *Passwords) derive(ctx context.Context, password string, salt []byte) ([]byte, error) {
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, passwordDigest), nil
}

func (p *Passwords) Record(ctx context.Context, password string) ([]byte, error) {
	record := make([]byte, 1+passwordSalt, RecordSize)
	record[0] = passwordFormat
	rand.Read(record[1:])
	digest, err := p.derive(ctx, password, record[1:])
	if err != nil {
		return nil, err
	}
	return append(record, digest...), nil
}

func (p *Passwords) Matches(ctx context.Context, password string, record []byte) (bool, error) {
	if len(record) != RecordSize {
		return false, nil
	}
	digest, err := p.derive(ctx, password, record[1:1+passwordSalt])
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(digest, record[1+passwordSalt:]) == 1 && record[0] == passwordFormat, nil
}

// Fingerprint derives a request fingerprint scoped to the caller-provided salt.
func (p *Passwords) Fingerprint(ctx context.Context, password string, salt [32]byte) ([]byte, error) {
	return p.derive(ctx, password, salt[:passwordSalt])
}
