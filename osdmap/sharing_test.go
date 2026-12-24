package osdmap

import (
	"reflect"
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// sharingFull has overrides of every kind, including one for a pool that does
// not exist.
func sharingFull() fullInput {
	in := newFull()
	pg, orphan := placement.PG{Pool: 1, Seed: 1}, placement.PG{Pool: 9, Seed: 1}
	in.upmap = map[placement.PG][]placement.OSD{{Pool: 1, Seed: 2}: {3, 1}}
	in.upmapItems = map[placement.PG][]placement.UpmapItem{{Pool: 2, Seed: 1}: {{From: 0, To: 1}}}
	in.upmapPrimaries = map[placement.PG]placement.OSD{{Pool: 2, Seed: 3}: 1}
	in.pgTemp = map[placement.PG][]placement.OSD{pg: {2, 1}, orphan: {0}}
	in.primaryTemp = map[placement.PG]placement.OSD{pg: 1, orphan: 0}
	return in
}

// mapAll returns the mapping of every PG.
func mapAll(t *testing.T, s *Snapshot) []placement.Mapping {
	t.Helper()
	var out []placement.Mapping
	for _, id := range s.PoolIDs() {
		p, _ := s.Pool(id)
		for seed := range p.PGNum {
			m, err := s.Placement().Map(placement.PG{Pool: id, Seed: seed})
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, m)
		}
	}
	return out
}

// Each update replaces the part it changes and shares the others. The old
// snapshot keeps its answers.
func TestApplySharesUnchangedData(t *testing.T) {
	pg := placement.PG{Pool: 1, Seed: 1}
	parts := func(s *Snapshot) map[string]uintptr {
		at := func(v any) uintptr { return reflect.ValueOf(v).Pointer() }
		return map[string]uintptr{
			"pools": at(s.spec.Pools), "osds": at(s.spec.OSDs), "crush": at(s.spec.CRUSH),
			"upmap": at(s.spec.PGUpmap), "items": at(s.spec.PGUpmapItems), "primaries": at(s.spec.PGUpmapPrimaries),
			"temp": at(s.spec.PGTemp), "primary temp": at(s.spec.PrimaryTemp),
		}
	}
	crush, _ := sampleCRUSH()
	for _, c := range []struct {
		name    string
		change  func(*incInput)
		changed []string
	}{
		{"nothing", func(*incInput) {}, nil},
		{"weight", func(in *incInput) { in.weight = map[int32]uint32{1: 5} }, []string{"osds"}},
		{"pool", func(in *incInput) { in.pools = map[int64][]byte{1: replicated(6).encode()} }, []string{"pools"}},
		{"pg_temp", func(in *incInput) { in.pgTemp = map[placement.PG][]placement.OSD{pg: {0}} }, []string{"temp"}},
		{"upmap", func(in *incInput) { in.oldUpmap = []placement.PG{{Pool: 1, Seed: 2}} }, []string{"upmap"}},
		{"crush", func(in *incInput) { in.crush = crush }, []string{"crush"}},
	} {
		s := mustDecode(t, sharingFull())
		before := mapAll(t, s)
		in := newInc(11)
		c.change(&in)
		next := mustApply(t, s, in)
		changed := map[string]bool{}
		for _, name := range c.changed {
			changed[name] = true
		}
		old := parts(s)
		for name, p := range parts(next) {
			if (p != old[name]) != changed[name] {
				t.Errorf("%s: %s changed: %v, want %v", c.name, name, p != old[name], changed[name])
			}
		}
		mapAll(t, next)
		if !reflect.DeepEqual(mapAll(t, s), before) {
			t.Errorf("%s: the old snapshot answers differently", c.name)
		}
	}
}

// An override of a missing pool takes effect when the pool appears, although
// the override table itself did not change.
func TestOverrideOfNewPool(t *testing.T) {
	full := sharingFull()
	in := newInc(11)
	in.pools = map[int64][]byte{9: replicated(4).encode()}
	in.names = map[int64]string{9: "nine"}
	next := mustApply(t, mustDecode(t, full), in)
	m, err := next.Placement().Map(placement.PG{Pool: 9, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Acting) != 1 || m.Acting[0] != 0 {
		t.Errorf("acting %v, want the pg_temp entry [0]", m.Acting)
	}
	full.id = at(11)
	full.pools[9], full.names[9] = in.pools[9], in.names[9]
	if !reflect.DeepEqual(next, mustDecode(t, full)) {
		t.Error("the updated snapshot differs from the full map")
	}
}

// A new CRUSH map must still have the rules of pools that did not change.
func TestNewCRUSHWithoutRule(t *testing.T) {
	full := newFull()
	s := mustDecode(t, full)
	in := newInc(11)
	var e encoder
	e.put(uint32(crushMagic), int32(0), uint32(0), int32(0), uint32(0), uint32(0), uint32(0))
	in.crush = e.b
	if next, err := s.Apply(in.encode(), in.id); err == nil || next != nil {
		t.Errorf("accepted a CRUSH map without the pools' rule: %v", err)
	}
}

// Dropped snapshots are freed while a later one that shares data with them
// stays in use.
func TestReleasedSnapshotsAreFreed(t *testing.T) {
	s := mustDecode(t, sharingFull())
	var snapshots []weak.Pointer[Snapshot]
	var clusters []weak.Pointer[placement.Cluster]
	var vectors []weak.Pointer[placement.OSDState]
	for epoch := uint32(11); epoch < 111; epoch++ {
		snapshots = append(snapshots, weak.Make(s))
		clusters = append(clusters, weak.Make(s.cluster))
		vectors = append(vectors, weak.Make(&s.spec.OSDs[0]))
		in := newInc(epoch)
		in.weight = map[int32]uint32{1: epoch}
		s = mustApply(t, s, in)
	}
	held := func() (n int) {
		for i := range snapshots {
			if snapshots[i].Value() != nil || clusters[i].Value() != nil || vectors[i].Value() != nil {
				n++
			}
		}
		return n
	}
	for range 50 {
		runtime.GC()
		if held() == 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if n := held(); n > 0 {
		t.Errorf("%d of %d released snapshots are still reachable", n, len(snapshots))
	}
	runtime.KeepAlive(s)
}
