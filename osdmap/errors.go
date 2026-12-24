package osdmap

import (
	"errors"
	"fmt"

	"github.com/JSYoo5B/ceph-crush-go/crush"
)

// Errors that tell a caller how to treat refused map bytes. Use errors.Is.
// Unsupported encodings and features wrap crush.ErrUnsupported instead.
var (
	// ErrCorrupt reports bytes that are not an intact map: truncated data,
	// inconsistent lengths or a checksum mismatch.
	ErrCorrupt = errors.New("osdmap: corrupt data")

	// ErrWrongMap reports an intact map whose cluster identity or epoch
	// differs from the one the caller expected.
	ErrWrongMap = errors.New("osdmap: unexpected cluster or epoch")

	// ErrStale reports an update that the snapshot already covers.
	ErrStale = errors.New("osdmap: update already covered")

	// ErrGap reports an update that needs an epoch the snapshot has not
	// reached.
	ErrGap = errors.New("osdmap: missing epoch before update")
)

func corrupt(field, format string, args ...any) error {
	return fmt.Errorf("%w: %s: %s", ErrCorrupt, field, fmt.Sprintf(format, args...))
}

func unsupported(field, format string, args ...any) error {
	return &crush.InputError{Field: field, Reason: fmt.Sprintf(format, args...), Err: crush.ErrUnsupported}
}
