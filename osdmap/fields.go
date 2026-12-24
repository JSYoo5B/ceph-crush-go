package osdmap

import (
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// sectionHeader is the size of a versioned section without its body.
const sectionHeader = 6

// pgSize is the encoded size of a PG key.
const pgSize = 17

func (r *reader) text() string { return string(r.blob()) }

func (r *reader) pool() placement.PoolID { return placement.PoolID(r.i64()) }

func (r *reader) osd() placement.OSD { return placement.OSD(r.i32()) }

func (r *reader) pg() placement.PG {
	r.u8() // version, always 1
	pg := placement.PG{Pool: r.pool(), Seed: r.u32()}
	r.u32() // former preferred OSD
	return pg
}

func (r *reader) osdList() []placement.OSD {
	n := r.count(4)
	if n == 0 {
		return nil
	}
	out := make([]placement.OSD, n)
	for i := range out {
		out[i] = r.osd()
	}
	return out
}

func (r *reader) upmapItems() []placement.UpmapItem {
	n := r.count(8)
	if n == 0 {
		return nil
	}
	out := make([]placement.UpmapItem, n)
	for i := range out {
		out[i] = placement.UpmapItem{From: r.osd(), To: r.osd()}
	}
	return out
}

func (r *reader) u32s() []uint32 {
	n := r.count(4)
	out := make([]uint32, n)
	for i := range out {
		out[i] = r.u32()
	}
	return out
}

func (r *reader) stringMap() map[string]string {
	return readMap(r, 8, (*reader).text, (*reader).text)
}

// readMap reads a counted sequence of keys and values. The size is the
// smallest encoding of one entry and bounds the allocation.
func readMap[K comparable, V any](r *reader, size int, key func(*reader) K, value func(*reader) V) map[K]V {
	n := r.count(size)
	if n == 0 {
		return nil
	}
	out := make(map[K]V, n)
	for range n {
		k := key(r)
		out[k] = value(r)
		if r.err() != nil {
			return nil
		}
	}
	return out
}

// readList reads a counted sequence like readMap.
func readList[V any](r *reader, size int, value func(*reader) V) []V {
	n := r.count(size)
	if n == 0 {
		return nil
	}
	out := make([]V, 0, n)
	for range n {
		out = append(out, value(r))
		if r.err() != nil {
			return nil
		}
	}
	return out
}

// skipList reads past a counted sequence of fields this package does not use.
func (r *reader) skipList(size int, entry func()) {
	for range r.count(size) {
		if entry(); r.err() != nil {
			return
		}
	}
}

// skipFixed reads past a counted sequence of entries with a fixed size.
func (r *reader) skipFixed(size int) { r.bytes(r.count(size) * size) }

// skipSection reads past a versioned section of any version.
func (r *reader) skipSection() {
	r.bytes(2)
	r.blob()
}

// skipSnapIntervals reads past the per-pool sets of removed snapshots.
func (r *reader) skipSnapIntervals() {
	r.skipList(12, func() {
		r.u64()
		r.skipFixed(16)
	})
}

// varint reads a little-endian base-128 number.
func (r *reader) varint() uint64 {
	var v uint64
	for shift := 0; shift < 70; shift += 7 {
		b := r.u8()
		if shift == 63 && b > 1 {
			break
		}
		v |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return v
		}
	}
	r.fail(corrupt(r.field, "number exceeds 64 bits"))
	return 0
}
