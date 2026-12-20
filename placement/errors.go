package placement

import (
	"errors"

	"github.com/JSYoo5B/ceph-crush-go/crush"
)

// Errors of the placement computation. Input refusals are *crush.InputError
// values wrapping crush.ErrInvalidInput or crush.ErrUnsupported.
var (
	// ErrNoPool reports a pool the cluster value does not have.
	ErrNoPool = errors.New("placement: no such pool")
	// ErrPGOutOfRange reports a PG seed that is not below the pool's PG
	// count.
	ErrPGOutOfRange = errors.New("placement: PG outside the pool")
)

func invalid(field, reason string) error {
	return &crush.InputError{Field: field, Reason: reason, Err: crush.ErrInvalidInput}
}

func unsupported(field, reason string) error {
	return &crush.InputError{Field: field, Reason: reason, Err: crush.ErrUnsupported}
}
