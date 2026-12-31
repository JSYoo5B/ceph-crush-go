package osdmap

import (
	"errors"
	"slices"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// checkOutcome requires a usable snapshot or an error of a documented kind.
func checkOutcome(t *testing.T, s *Snapshot, err error) {
	t.Helper()
	if (s == nil) == (err == nil) {
		t.Fatalf("snapshot %v with error %v", s, err)
	}
	if err != nil {
		for _, kind := range []error{ErrCorrupt, ErrWrongMap, crush.ErrUnsupported, crush.ErrInvalidInput} {
			if errors.Is(err, kind) {
				return
			}
		}
		t.Fatalf("undocumented error %v", err)
	}
	// Placement is not computed. Its cost depends on the CRUSH rule and retry
	// settings, which a fuzzer raises until one call looks like a hang.
	for _, id := range s.PoolIDs() {
		if p, ok := s.Pool(id); !ok || p.ID != id {
			t.Fatalf("listed pool %d is missing", id)
		}
	}
	for id := range min(s.MaxOSD(), 64) {
		s.OSD(placement.OSD(id))
	}
}

// identityOf returns the stored identity, so that the fuzzer is not stopped
// by the comparison with an expected one.
func identityOf(data []byte) Identity {
	id, _ := Inspect(data)
	return id
}

func fuzzFull() fullInput {
	pg := placement.PG{Pool: 1, Seed: 3}
	in := newFull()
	p := poolInput{typ: 3, size: 4, pgs: 8, flags: uint64(PoolECOptimizations), nonPrimary: []byte{2, 0},
		snapSeq: 1, snaps: map[uint64][]byte{1: snapRecord(1, 0, 0, "s")}, stretch: true}
	in.pools[1] = p.encode()
	in.addrs[1] = addrList(rawAddr(2, 8, inet6([16]byte{0: 0xfe, 15: 1}, 1, 3)))
	in.affinity = []uint32{0, 1, 2, 3}
	in.pgTemp = map[placement.PG][]placement.OSD{pg: {2, 1, 0, 3}}
	in.primaryTemp = map[placement.PG]placement.OSD{pg: 1}
	in.profiles = map[string]map[string]string{"ec": {"k": "2"}}
	in.upmap = map[placement.PG][]placement.OSD{pg: {1, 2, 3, 0}}
	in.upmapItems = map[placement.PG][]placement.UpmapItem{pg: {{From: 1, To: 2}}}
	in.upmapPrimaries = map[placement.PG]placement.OSD{pg: 2}
	return in
}

// FuzzDecode repairs the checksum so that changes reach the inner decoders.
func FuzzDecode(f *testing.F) {
	f.Add(newFull().encode())
	f.Add(fuzzFull().encode())
	client := newFull()
	p := replicated(8)
	p.version = 14
	client.pools[1] = p.encode()
	f.Add(client.encode())
	f.Fuzz(func(t *testing.T, data []byte) {
		data = slices.Clone(data)
		reseal(data)
		s, err := Decode(data, identityOf(data))
		checkOutcome(t, s, err)
	})
}

// FuzzApply is FuzzDecode for incrementals. The identity is fixed because
// Apply refuses any other before it reads the data.
func FuzzApply(f *testing.F) {
	base := mustDecode(f, fuzzFull())
	pg := placement.PG{Pool: 1, Seed: 3}
	in := newInc(11)
	in.flags, in.release, in.maxOSD = 1, 20, 6
	in.crush, _ = sampleCRUSH()
	in.pools = map[int64][]byte{3: replicated(8).encode()}
	in.names = map[int64]string{3: "three"}
	in.oldPools = []int64{2}
	in.up = map[int32][]byte{1: addrList(rawAddr(2, 1, inet(1, 2, 3, 4, 5)))}
	in.state = map[int32]uint32{0: 1, 2: 0}
	in.weight = map[int32]uint32{5: 3}
	in.affinity = map[int32]uint32{1: 3}
	in.pgTemp = map[placement.PG][]placement.OSD{pg: nil}
	in.primaryTemp = map[placement.PG]placement.OSD{pg: -1}
	in.profiles = map[string]map[string]string{"x": {"k": "2"}}
	in.oldProfiles = []string{"ec"}
	in.upmap = map[placement.PG][]placement.OSD{pg: {1}}
	in.oldUpmapItems = []placement.PG{pg}
	in.upmapPrimaries = map[placement.PG]placement.OSD{pg: 0}
	f.Add(in.encode())
	p := replicated(8)
	p.version = 14
	in.pools[3] = p.encode()
	f.Add(in.encode())
	full := newFull()
	full.id = at(11)
	whole := newInc(11)
	whole.full = full.encode()
	f.Add(whole.encode())
	f.Fuzz(func(t *testing.T, data []byte) {
		data = slices.Clone(data)
		if len(data) >= 32 {
			copy(data[2*sectionHeader:], (&encoder{}).put(testFSID, uint32(11)).b)
		}
		reseal(data)
		s, err := base.Apply(data, at(11))
		checkOutcome(t, s, err)
		if base.Identity() != at(10) || base.MaxOSD() != 4 || len(base.PoolIDs()) != 2 {
			t.Fatal("the previous snapshot changed")
		}
	})
}
