package convert

import (
	"fmt"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// osdExists is the exists bit of an OSD state.
const osdExists = 1

// StoredOSDs holds an OSDMap epoch and its state and in-weight vectors.
// Each vector has MaxOSD entries indexed by OSD ID, including removed OSDs.
type StoredOSDs struct {
	Epoch   uint32
	MaxOSD  int32
	State   []uint32
	Weights []uint32
}

// ReadStoredOSDs reads the state and in-weight vectors from a binary
// OSDMap exported by ceph osd getmap. The caller owns both slices.
// The reader rejects client data versions below 5, truncated input in
// the fields it reads and vector lengths inconsistent with max_osd.
//
// The layout was determined from OSDMap::encode. Pool records are skipped
// by their encoded lengths. Parsing stops after the in-weights.
func ReadStoredOSDs(bin []byte) (StoredOSDs, error) {
	return readStoredOSDs(&reader{b: bin})
}

// StoredCRUSH returns the CRUSH map embedded in a binary OSDMap. The result
// shares bin. It has the format CRUSHStored reads.
func StoredCRUSH(bin []byte) ([]byte, error) {
	r := &reader{b: bin}
	if _, err := readStoredOSDs(r); err != nil {
		return nil, err
	}
	skip := func(size int) {
		n := int(r.u32())
		if r.err == nil && n > len(r.b)/size {
			r.err = fmt.Errorf("%d entries of %d bytes", n, size)
		}
		if r.err == nil {
			r.take(n * size)
		}
	}
	const pgSize = 17
	for n := r.u32(); n > 0 && r.err == nil; n-- { // client addresses
		r.u8() // marker of a list
		for m := r.u32(); m > 0 && r.err == nil; m-- {
			r.take(3) // marker of an address, version, compat version
			skip(1)
		}
	}
	for n := r.u32(); n > 0 && r.err == nil; n-- { // pg_temp
		r.take(pgSize)
		skip(4)
	}
	skip(pgSize + 4) // primary_temp
	skip(4)          // primary affinity
	n := int(r.u32())
	if r.err == nil && n > len(r.b) {
		r.err = fmt.Errorf("CRUSH map of %d bytes", n)
	}
	if r.err != nil {
		return nil, fmt.Errorf("osdmap: %v", r.err)
	}
	return r.take(n), nil
}

func readStoredOSDs(r *reader) (StoredOSDs, error) {
	r.u8()  // version
	r.u8()  // compat version
	r.u32() // length
	v := r.u8()
	r.u8()  // compat version
	r.u32() // length
	if r.err == nil && v < 5 {
		return StoredOSDs{}, fmt.Errorf("osdmap: client data version %d", v)
	}
	r.take(16) // fsid
	var s StoredOSDs
	s.Epoch = r.u32()
	r.take(16) // created, modified
	pools := int(r.u32())
	for range pools {
		if r.err != nil {
			break
		}
		r.take(8) // pool ID
		r.u8()    // version
		r.u8()    // compat version
		n := int(r.u32())
		if n > len(r.b) {
			return StoredOSDs{}, fmt.Errorf("osdmap: pool entry length %d", n)
		}
		r.take(n)
	}
	names := int(r.u32())
	for range names {
		if r.err != nil {
			break
		}
		r.take(8) // pool ID
		n := int(r.u32())
		if n > len(r.b) {
			return StoredOSDs{}, fmt.Errorf("osdmap: pool name length %d", n)
		}
		r.take(n)
	}
	r.u32() // pool_max
	r.u32() // flags
	s.MaxOSD = int32(r.u32())
	vec := func() []uint32 {
		n := int(r.u32())
		if r.err != nil || n > len(r.b)/4 {
			r.err = fmt.Errorf("vector length %d", n)
			return nil
		}
		out := make([]uint32, n)
		for i := range out {
			out[i] = r.u32()
		}
		return out
	}
	s.State = vec()
	s.Weights = vec()
	if r.err != nil {
		return StoredOSDs{}, fmt.Errorf("osdmap: %v", r.err)
	}
	if s.MaxOSD < 0 || len(s.State) != int(s.MaxOSD) || len(s.Weights) != int(s.MaxOSD) {
		return StoredOSDs{}, fmt.Errorf("osdmap: max_osd %d, %d states, %d weights", s.MaxOSD, len(s.State), len(s.Weights))
	}
	return s, nil
}

// OSDMapStored converts a JSON dump and binary OSDMap from the same epoch.
// It returns an error if the epoch, max_osd, existence bits or weights of
// existing OSDs disagree. The result shares m and owns the decoded data.
//
// Removing an OSD clears its state but can leave its weight in the binary
// map. CRUSH still uses that weight before placement filters the result.
func OSDMapStored(raw, bin []byte, m *crush.Map) (placement.Spec, error) {
	s, err := OSDMap(raw, m)
	if err != nil {
		return placement.Spec{}, err
	}
	st, err := ReadStoredOSDs(bin)
	if err != nil {
		return placement.Spec{}, err
	}
	if st.Epoch != s.Epoch || int(st.MaxOSD) != len(s.OSDs) {
		return placement.Spec{}, fmt.Errorf("osdmap: epoch %d max_osd %d, dump epoch %d max_osd %d", st.Epoch, st.MaxOSD, s.Epoch, len(s.OSDs))
	}
	for i := range s.OSDs {
		o := &s.OSDs[i]
		if (st.State[i]&osdExists != 0) != o.Exists {
			return placement.Spec{}, fmt.Errorf("osdmap: osd.%d exists bit differs from the dump", i)
		}
		if o.Exists {
			if st.Weights[i] != o.Weight {
				return placement.Spec{}, fmt.Errorf("osdmap: osd.%d weight %#x, dump %#x", i, st.Weights[i], o.Weight)
			}
			continue
		}
		o.Weight = st.Weights[i]
	}
	return s, nil
}
