package crush

import "errors"

var (
	// ErrInvalidInput identifies inconsistent data such as a missing bucket
	// reference. Use errors.As to inspect the InputError field and reason.
	ErrInvalidInput = errors.New("crush: invalid input")

	// ErrUnsupported identifies unsupported features, undefined selection
	// results and inputs exceeding the library's execution limits.
	ErrUnsupported = errors.New("crush: unsupported input")
)

// InputError describes a refused input. It names the field and the reason
// and wraps ErrInvalidInput or ErrUnsupported for errors.Is.
type InputError struct {
	// Field locates the refused value, for example "buckets[3].items[1]".
	Field string
	// Reason explains why the value was refused.
	Reason string
	// Err is ErrInvalidInput or ErrUnsupported.
	Err error
}

// Error returns the field, the reason and the kind of the refusal.
func (e *InputError) Error() string {
	return e.Err.Error() + ": " + e.Field + ": " + e.Reason
}

// Unwrap returns the sentinel the error wraps.
func (e *InputError) Unwrap() error { return e.Err }

// within prefixes the field of a refusal from a nested check. Checks that run
// for every element name fields relative to it, so that a valid map does not
// pay for formatting positions.
func within(prefix string, err error) error {
	if e, ok := err.(*InputError); ok {
		e.Field = prefix + e.Field
	}
	return err
}

func invalid(field, reason string) error {
	return &InputError{Field: field, Reason: reason, Err: ErrInvalidInput}
}

func unsupported(field, reason string) error {
	return &InputError{Field: field, Reason: reason, Err: ErrUnsupported}
}
