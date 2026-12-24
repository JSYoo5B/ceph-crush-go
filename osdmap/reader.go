package osdmap

import "encoding/binary"

// reader consumes little-endian fields from a byte slice. After the first
// failure every read returns a zero value, so a decoder can read a group of
// fields and check err once. Readers of nested sections share the error of
// the reader they came from.
type reader struct {
	b     []byte
	field string // names the enclosing structure in errors
	first *error
}

func newReader(field string, b []byte) *reader {
	return &reader{b: b, field: field, first: new(error)}
}

// err returns the first failure of this reader or any related section.
func (r *reader) err() error { return *r.first }

// fail records err unless an earlier failure exists.
func (r *reader) fail(err error) {
	if *r.first == nil {
		*r.first = err
	}
}

// remaining returns the number of unread bytes, or zero after a failure.
func (r *reader) remaining() int {
	if r.err() != nil {
		return 0
	}
	return len(r.b)
}

// bytes returns the next n bytes without copying them. Clone the result
// before retaining it: it aliases the caller's input.
func (r *reader) bytes(n int) []byte {
	if r.err() != nil {
		return nil
	}
	if n < 0 || n > len(r.b) {
		r.fail(corrupt(r.field, "need %d bytes, %d remain", n, len(r.b)))
		return nil
	}
	out := r.b[:n:n]
	r.b = r.b[n:]
	return out
}

func (r *reader) u8() uint8 {
	if b := r.bytes(1); b != nil {
		return b[0]
	}
	return 0
}

func (r *reader) u16() uint16 {
	if b := r.bytes(2); b != nil {
		return binary.LittleEndian.Uint16(b)
	}
	return 0
}

func (r *reader) u32() uint32 {
	if b := r.bytes(4); b != nil {
		return binary.LittleEndian.Uint32(b)
	}
	return 0
}

func (r *reader) u64() uint64 {
	if b := r.bytes(8); b != nil {
		return binary.LittleEndian.Uint64(b)
	}
	return 0
}

func (r *reader) i32() int32 { return int32(r.u32()) }
func (r *reader) i64() int64 { return int64(r.u64()) }

// length checks n elements of at least size bytes each against the unread
// input, so that a caller can allocate for the returned count.
func (r *reader) length(n uint32, size int) int {
	if r.err() != nil {
		return 0
	}
	if uint64(n)*uint64(size) > uint64(len(r.b)) {
		r.fail(corrupt(r.field, "%d elements of at least %d bytes, %d bytes remain", n, size, len(r.b)))
		return 0
	}
	return int(n)
}

// count reads a 32-bit element count and checks it with length. The size
// must be positive.
func (r *reader) count(size int) int { return r.length(r.u32(), size) }

// blob reads a 32-bit length and that many bytes. The result aliases the
// input like that of bytes.
func (r *reader) blob() []byte { return r.bytes(r.count(1)) }

// section reads a versioned header: the struct version, the oldest version
// able to read it and the body length. It returns the version and a reader
// limited to the body. A body that only versions above supported can read is
// refused. Unread body bytes are fields added by a compatible newer version;
// the parent reader is already positioned after them.
func (r *reader) section(field string, supported uint8) (uint8, *reader) {
	version, compat, body := r.header(field)
	r.require(field, compat, supported)
	return version, body
}

// header reads a section header without judging whether the body can be
// read. The caller passes the second result to require.
func (r *reader) header(field string) (version, compat uint8, body *reader) {
	version, compat = r.u8(), r.u8()
	return version, compat, &reader{b: r.blob(), field: field, first: r.first}
}

func (r *reader) require(field string, compat, supported uint8) {
	if compat > supported {
		r.fail(unsupported(field, "encoding requires version %d, supported up to %d", compat, supported))
	}
}
