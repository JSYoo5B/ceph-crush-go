package osdmap

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

func TestPoolSnapshotUpdates(t *testing.T) {
	first := PoolSnap{ID: 1, Name: "first", CreatedAt: time.Unix(100, 123456789).UTC()}
	second := PoolSnap{ID: 2, Name: "second", CreatedAt: time.Unix(101, 1).UTC()}
	p := replicated(8)
	p.snapSeq = 1
	p.snaps = map[uint64][]byte{1: snapRecord(1, 100, 123456789, "first")}
	in := newFull()
	in.pools[1] = p.encode()
	original := mustDecode(t, in)

	apply := func(s *Snapshot, epoch uint32) *Snapshot {
		t.Helper()
		update := newInc(epoch)
		update.pools = map[int64][]byte{1: p.encode()}
		next, err := s.Apply(update.encode(), at(epoch))
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	p.snapSeq = 2
	p.snaps[2] = snapRecord(2, 101, 1, "second")
	both := apply(original, 11)
	delete(p.snaps, 1)
	remaining := apply(both, 12)

	returned, _ := both.Pool(1)
	clear(returned.Snaps)
	for s, want := range map[*Snapshot][]PoolSnap{
		original: {first}, both: {first, second}, remaining: {second},
	} {
		got, ok := s.PoolByName("one")
		if !ok || !slices.Equal(got.Snaps, want) {
			t.Errorf("epoch %d: snapshots %v, want %v", s.Identity().Epoch, got.Snaps, want)
		}
	}
}

func TestMalformedPoolSnapshot(t *testing.T) {
	base := mustDecode(t, newFull())
	record := snapRecord(1, 123, 456, "first")
	for name, data := range map[string][]byte{
		"seconds":          record[:11],
		"nanoseconds":      record[:15],
		"name":             record[:len(record)-1],
		"invalid fraction": snapRecord(1, 123, 1_000_000_000, "first"),
	} {
		p := replicated(8)
		p.snapSeq, p.snaps = 1, map[uint64][]byte{1: data}
		full, update := newFull(), newInc(11)
		full.pools[1] = p.encode()
		update.pools = map[int64][]byte{1: full.pools[1]}
		if got, err := Decode(full.encode(), full.id); got != nil || !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: Decode got %v, %v", name, got, err)
		}
		if got, err := base.Apply(update.encode(), update.id); got != nil || !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: Apply got %v, %v", name, got, err)
		}
	}
}

func TestApplyEpochOrder(t *testing.T) {
	s := mustDecode(t, newFull())
	other := func(epoch uint32) Identity {
		id := at(epoch)
		id.FSID[3]++
		return id
	}
	valid := newInc(11).encode()
	garbage := []byte("not a map")
	for name, c := range map[string]struct {
		data []byte
		id   Identity
		want error
	}{
		// The announced identity decides before any data is read.
		"other cluster, old epoch":  {garbage, other(3), ErrWrongMap},
		"other cluster, next epoch": {valid, other(11), ErrWrongMap},
		"other cluster, far epoch":  {garbage, other(40), ErrWrongMap},
		"same epoch":                {garbage, at(10), ErrStale},
		"earlier epoch":             {garbage, at(9), ErrStale},
		"epoch zero":                {garbage, at(0), ErrStale},
		"skipped epoch":             {garbage, at(12), ErrGap},
		"last epoch":                {garbage, at(1<<32 - 1), ErrGap},
		"garbage":                   {garbage, at(11), ErrCorrupt},
		"content of another epoch":  {newInc(12).encode(), at(11), ErrWrongMap},
	} {
		got, err := s.Apply(c.data, c.id)
		if got != nil || !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
		if err != nil && !strings.HasPrefix(err.Error(), c.want.Error()+": ") {
			t.Errorf("%s: message %q", name, err)
		}
		for _, kind := range []error{ErrWrongMap, ErrStale, ErrGap, ErrCorrupt, crush.ErrUnsupported} {
			if kind != c.want && errors.Is(err, kind) {
				t.Errorf("%s: error also matches %v", name, kind)
			}
		}
	}
	foreign := newInc(11)
	foreign.id = other(11)
	if _, err := s.Apply(foreign.encode(), at(11)); !errors.Is(err, ErrWrongMap) {
		t.Errorf("content of another cluster: %v", err)
	}
	if !reflect.DeepEqual(s, mustDecode(t, newFull())) {
		t.Error("a refused update changed the snapshot")
	}
}

func TestApplyRefusals(t *testing.T) {
	bad, _ := sampleCRUSH()
	for name, c := range map[string]struct {
		change func(*incInput)
		want   error
	}{
		"old client data":   {func(in *incInput) { in.version = 7 }, crush.ErrUnsupported},
		"old OSD data":      {func(in *incInput) { in.osdVersion = 8 }, crush.ErrUnsupported},
		"too many OSDs":     {func(in *incInput) { in.maxOSD = OSDLimit + 1 }, crush.ErrUnsupported},
		"negative OSD":      {func(in *incInput) { in.weight = map[int32]uint32{-1: 1} }, ErrCorrupt},
		"weight beyond":     {func(in *incInput) { in.weight = map[int32]uint32{4: 1} }, ErrCorrupt},
		"affinity beyond":   {func(in *incInput) { in.affinity = map[int32]uint32{4: 1} }, ErrCorrupt},
		"state beyond":      {func(in *incInput) { in.state = map[int32]uint32{4: 1} }, ErrCorrupt},
		"up beyond":         {func(in *incInput) { in.up = map[int32][]byte{4: noAddrs} }, ErrCorrupt},
		"beyond new size":   {func(in *incInput) { in.maxOSD = 2; in.state = map[int32]uint32{3: 1} }, ErrCorrupt},
		"CRUSH map":         {func(in *incInput) { in.crush = bad[:30] }, ErrCorrupt},
		"embedded full map": {func(in *incInput) { in.full = newFull().encode() }, ErrWrongMap},
		"damaged full map": {func(in *incInput) {
			full := newFull()
			full.id = at(11)
			in.full = full.encode()
			in.full[40] ^= 1
		}, ErrCorrupt},
	} {
		s := mustDecode(t, newFull())
		in := newInc(11)
		c.change(&in)
		if got, err := s.Apply(in.encode(), in.id); got != nil || !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
		if !reflect.DeepEqual(s, mustDecode(t, newFull())) {
			t.Errorf("%s: the refused update changed the snapshot", name)
		}
	}
}

func TestApplyWithoutChanges(t *testing.T) {
	full := newFull()
	s := mustDecode(t, full)
	next := mustApply(t, s, newInc(11))
	if next.CRUSH() != s.CRUSH() {
		t.Error("the CRUSH map was rebuilt")
	}
	full.id = at(11)
	if want := mustDecode(t, full); !reflect.DeepEqual(next, want) {
		t.Errorf("got %+v\nwant %+v", next.st, want.st)
	}
	if s.Identity() != at(10) || next.Identity() != at(11) || next.Placement().Epoch() != 11 {
		t.Errorf("epochs %v and %v", s.Identity(), next.Identity())
	}
}

func TestApplyNewCRUSH(t *testing.T) {
	s := mustDecode(t, newFull())
	in := newInc(11)
	in.crush, _ = sampleCRUSH()
	next := mustApply(t, s, in)
	if next.CRUSH() == s.CRUSH() || !reflect.DeepEqual(next.CRUSH(), s.CRUSH()) {
		t.Error("the update's CRUSH map was not used")
	}
}

func TestApplyFullMap(t *testing.T) {
	s := mustDecode(t, newFull())
	full := newFull()
	full.id = at(11)
	delete(full.pools, 2)
	delete(full.names, 2)
	in := newInc(11)
	in.full = full.encode()
	in.weight = map[int32]uint32{0: 1} // superseded by the full map
	if next := mustApply(t, s, in); !reflect.DeepEqual(next, mustDecode(t, full)) {
		t.Errorf("got %+v", next.st)
	}
}

func TestApplyOSDs(t *testing.T) {
	const autoOut, isNew, stop, other = osdAutoOut, osdNew, osdStop, 1 << 9
	const alive = osdExists | osdUp
	newAddr := addrList(rawAddr(2, 50, inet(10, 0, 0, 50, 1)))
	type want struct {
		bits, weight, affinity, nonce uint32 // nonce 0 means no address
	}
	for name, c := range map[string]struct {
		bits   uint32 // of osd.1, which has weight 0x9000 and affinity 0x4000
		change func(*incInput)
		want   want
	}{
		"mark down": {alive, func(in *incInput) { in.state = map[int32]uint32{1: osdUp} },
			want{osdExists, 0x9000, 0x4000, 1}},
		"zero marks down": {alive, func(in *incInput) { in.state = map[int32]uint32{1: 0} },
			want{osdExists, 0x9000, 0x4000, 1}},
		"zero marks up": {osdExists, func(in *incInput) { in.state = map[int32]uint32{1: 0} },
			want{alive, 0x9000, 0x4000, 1}},
		"toggle other bits": {alive | stop, func(in *incInput) { in.state = map[int32]uint32{1: stop | other} },
			want{alive | other, 0x9000, 0x4000, 1}},
		"remove": {osdExists | autoOut | other, func(in *incInput) { in.state = map[int32]uint32{1: osdExists} },
			want{0, 0x9000, 0x10000, 0}},
		"create": {0, func(in *incInput) { in.state = map[int32]uint32{1: osdExists | isNew} },
			want{osdExists | isNew, 0x9000, 0x4000, 1}},
		"remove after changes": {alive, func(in *incInput) {
			in.weight = map[int32]uint32{1: 0x5000}
			in.affinity = map[int32]uint32{1: 0x100}
			in.state = map[int32]uint32{1: osdExists}
		}, want{0, 0x5000, 0x10000, 0}},
		"remove and boot": {alive, func(in *incInput) {
			in.state = map[int32]uint32{1: osdExists}
			in.up = map[int32][]byte{1: newAddr}
		}, want{alive, 0x9000, 0x10000, 50}},
		"boot": {osdExists | stop | other, func(in *incInput) { in.up = map[int32][]byte{1: newAddr} },
			want{alive | other, 0x9000, 0x4000, 50}},
		"mark in": {alive | autoOut | isNew | other, func(in *incInput) { in.weight = map[int32]uint32{1: 0x10000} },
			want{alive | other, 0x10000, 0x4000, 1}},
		"mark in creates": {0, func(in *incInput) { in.weight = map[int32]uint32{1: 1} },
			want{osdExists, 1, 0x4000, 1}},
		"mark out": {alive | autoOut | isNew, func(in *incInput) { in.weight = map[int32]uint32{1: 0} },
			want{alive | autoOut | isNew, 0, 0x4000, 1}},
		"affinity": {alive, func(in *incInput) { in.affinity = map[int32]uint32{1: 0} },
			want{alive, 0x9000, 0, 1}},
	} {
		full := newFull()
		full.state[1], full.weight[1] = c.bits, 0x9000
		full.affinity = []uint32{0x10000, 0x4000, 0x10000, 0x10000}
		in := newInc(11)
		c.change(&in)
		s := mustDecode(t, full)
		next := mustApply(t, s, in)
		o, _ := next.OSD(1)
		got := want{bits: o.StateBits, weight: o.Weight, affinity: o.PrimaryAffinity}
		if len(o.Addrs) > 0 {
			got.nonce = o.Addrs[0].Nonce
		}
		if got != c.want || o.Exists != (c.want.bits&osdExists != 0) || o.Up != (c.want.bits&osdUp != 0) {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
		if other, _ := next.OSD(2); other.StateBits != alive || other.Weight != 0x10000 {
			t.Errorf("%s: osd.2 changed: %+v", name, other)
		}
		if !reflect.DeepEqual(s, mustDecode(t, full)) {
			t.Errorf("%s: the previous snapshot changed", name)
		}
	}
}

func TestApplyMaxOSD(t *testing.T) {
	full := newFull()
	full.affinity = []uint32{1, 2, 3, 4}
	s := mustDecode(t, full)
	in := newInc(11)
	in.maxOSD = 6
	in.weight = map[int32]uint32{5: 0x10000}
	grown := mustApply(t, s, in)
	if o, _ := grown.OSD(4); grown.MaxOSD() != 6 || !reflect.DeepEqual(o, OSD{OSDState: placement.OSDState{PrimaryAffinity: 0x10000}}) {
		t.Errorf("max OSD %d, new entry %+v", grown.MaxOSD(), o)
	}
	if o, _ := grown.OSD(5); !o.Exists || o.Weight != 0x10000 {
		t.Errorf("osd.5 %+v", o)
	}
	in = newInc(12)
	in.maxOSD = 2
	small := mustApply(t, grown, in)
	if o, _ := small.OSD(1); small.MaxOSD() != 2 || o.PrimaryAffinity != 2 {
		t.Errorf("max OSD %d, osd.1 %+v", small.MaxOSD(), o)
	}
	in = newInc(13)
	in.maxOSD = 4
	// An entry that was cut off does not come back.
	if o, _ := mustApply(t, small, in).OSD(3); o.Exists || o.Weight != 0 || o.PrimaryAffinity != 0x10000 {
		t.Errorf("osd.3 %+v", o)
	}
	in = newInc(13)
	in.maxOSD = 0
	if got := mustApply(t, small, in).MaxOSD(); got != 0 {
		t.Errorf("max OSD %d, want 0", got)
	}
}

func TestApplyPools(t *testing.T) {
	s := mustDecode(t, newFull())
	in := newInc(11)
	in.pools = map[int64][]byte{1: replicated(16).encode(), 3: replicated(2).encode(), 4: replicated(2).encode()}
	in.names = map[int64]string{2: "renamed", 3: "three", 4: "gone"}
	in.oldPools = []int64{4}
	next := mustApply(t, s, in)
	if got := next.PoolIDs(); !slices.Equal(got, []placement.PoolID{1, 2, 3}) {
		t.Errorf("pools %v", got)
	}
	if p, _ := next.Pool(1); p.PGNum != 16 || p.Name != "one" {
		t.Errorf("pool 1 %+v", p)
	}
	if p, ok := next.PoolByName("renamed"); !ok || p.ID != 2 || p.PGNum != 4 {
		t.Errorf("renamed pool %+v", p)
	}
	for _, name := range []string{"two", "gone"} {
		if _, ok := next.PoolByName(name); ok {
			t.Errorf("pool %s exists", name)
		}
	}
	if _, err := next.Placement().Map(placement.PG{Pool: 1, Seed: 15}); err != nil {
		t.Errorf("placement of the grown pool: %v", err)
	}
	if p, ok := s.PoolByName("two"); !ok || p.ID != 2 {
		t.Errorf("previous snapshot %+v", p)
	}
}

func TestApplyOverrides(t *testing.T) {
	a, b, c := placement.PG{Pool: 1}, placement.PG{Pool: 1, Seed: 1}, placement.PG{Pool: 2}
	type set = []placement.OSD
	full := newFull()
	full.pgTemp = map[placement.PG][]placement.OSD{a: {1}, b: {2}}
	full.primaryTemp = map[placement.PG]placement.OSD{a: 1, b: 2}
	full.upmap = map[placement.PG][]placement.OSD{a: {0, 1}, b: {1, 2}}
	full.upmapItems = map[placement.PG][]placement.UpmapItem{a: {{From: 0, To: 1}}, b: {{From: 1, To: 2}}}
	full.upmapPrimaries = map[placement.PG]placement.OSD{a: 1, b: 2}
	in := newInc(11)
	in.pgTemp = map[placement.PG][]placement.OSD{a: nil, b: {3, 0}, c: {0}}
	in.primaryTemp = map[placement.PG]placement.OSD{a: -1, b: 3, c: 0}
	in.upmap = map[placement.PG][]placement.OSD{b: {2, 3}, c: {3}}
	in.oldUpmap = []placement.PG{a, c} // removal follows addition
	in.upmapItems = map[placement.PG][]placement.UpmapItem{c: {{From: 2, To: 3}, {From: 0, To: 1}}}
	in.oldUpmapItems = []placement.PG{a}
	in.upmapPrimaries = map[placement.PG]placement.OSD{c: 3}
	in.oldUpmapPrimaries = []placement.PG{b}
	s := mustDecode(t, full)
	st := mustApply(t, s, in).st
	for name, c := range map[string]struct{ got, want any }{
		"pg_temp":      {st.pgTemp, map[placement.PG]set{b: {3, 0}, c: {0}}},
		"primary_temp": {st.primaryTemp, map[placement.PG]placement.OSD{b: 3, c: 0}},
		"upmap":        {st.upmap, map[placement.PG]set{b: {2, 3}}},
		"upmap items": {st.upmapItems, map[placement.PG][]placement.UpmapItem{
			b: {{From: 1, To: 2}}, c: {{From: 2, To: 3}, {From: 0, To: 1}}}},
		"upmap primaries": {st.upmapPrimaries, map[placement.PG]placement.OSD{a: 1, c: 3}},
	} {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s: got %v, want %v", name, c.got, c.want)
		}
	}
	if !reflect.DeepEqual(s, mustDecode(t, full)) {
		t.Error("the previous snapshot changed")
	}
}

// A map can keep overrides of a deleted pool. They must not make the map
// unusable, and a pool that reuses the ID in a later epoch sees them again.
func TestOverridesOfDeletedPool(t *testing.T) {
	pg := placement.PG{Pool: 1, Seed: 2}
	full := newFull()
	full.pgTemp = map[placement.PG][]placement.OSD{pg: {3, 2}, {Pool: 2}: {1}}
	full.primaryTemp = map[placement.PG]placement.OSD{pg: 2}
	full.upmap = map[placement.PG][]placement.OSD{pg: {1, 2}}
	full.upmapItems = map[placement.PG][]placement.UpmapItem{pg: {{From: 1, To: 2}}}
	full.upmapPrimaries = map[placement.PG]placement.OSD{pg: 2}
	in := newInc(11)
	in.oldPools = []int64{1}
	gone := mustApply(t, mustDecode(t, full), in)
	if _, err := gone.Placement().Map(pg); !errors.Is(err, placement.ErrNoPool) {
		t.Errorf("deleted pool: %v", err)
	}
	if m, err := gone.Placement().Map(placement.PG{Pool: 2}); err != nil || !slices.Equal(m.Acting, []placement.OSD{1}) {
		t.Errorf("remaining pool: %+v, %v", m, err)
	}
	in = newInc(12)
	in.pools = map[int64][]byte{1: replicated(8).encode()}
	m, err := mustApply(t, gone, in).Placement().Map(pg)
	if err != nil || !slices.Equal(m.Acting, []placement.OSD{3, 2}) || m.ActingPrimary != 2 {
		t.Errorf("recreated pool: %+v, %v", m, err)
	}
}

func TestApplyProfiles(t *testing.T) {
	full := newFull()
	full.profiles = map[string]map[string]string{"a": {"k": "2"}, "b": {"k": "3"}, "c": {"k": "4"}}
	in := newInc(11)
	in.oldProfiles = []string{"a", "b"}
	in.profiles = map[string]map[string]string{"b": {"k": "8"}} // removed, then added
	s := mustApply(t, mustDecode(t, full), in)
	want := map[string]map[string]string{"b": {"k": "8"}, "c": {"k": "4"}}
	if !reflect.DeepEqual(s.st.profiles, want) {
		t.Errorf("got %v, want %v", s.st.profiles, want)
	}
}

func TestApplyFlags(t *testing.T) {
	const legacy, deletes, logLimit = 7 << 16, 1 << 19, 1 << 22
	for name, c := range map[string]struct {
		flags   int32
		release uint8
		want    Flags
		wantRel Release
	}{
		"unchanged":        {-1, 0xff, legacy, 0},
		"flags":            {5, 0xff, 5, 0},
		"cleared":          {0, 0xff, 0, 0},
		"before Luminous":  {-1, 11, legacy, 11},
		"Luminous":         {-1, 12, deletes, 12},
		"Mimic":            {1, 13, 1 | deletes, 13},
		"Nautilus":         {1 | legacy, 14, 1 | deletes | logLimit, 14},
		"release cleared":  {-1, 0, legacy, 0},
		"unset release id": {3, 0x80, 3, 0},
	} {
		full := newFull()
		full.release, full.flags = 0, legacy
		in := newInc(11)
		in.flags, in.release = c.flags, c.release
		s := mustApply(t, mustDecode(t, full), in)
		if s.Flags() != c.want || s.RequiredRelease() != c.wantRel {
			t.Errorf("%s: flags %#x release %d, want %#x and %d", name, s.Flags(), s.RequiredRelease(), c.want, c.wantRel)
		}
	}
}

// Readers keep using a snapshot while updates build on it. The race detector
// reports any write to shared data.
func TestConcurrentApply(t *testing.T) {
	full := newFull()
	pg := placement.PG{Pool: 1, Seed: 1}
	full.pgTemp = map[placement.PG][]placement.OSD{pg: {2, 1}}
	s := mustDecode(t, full)
	want, err := s.Placement().Map(pg)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var readers, writers sync.WaitGroup
	for range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				got, err := s.Placement().Map(pg)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("mapping %+v, %v", got, err)
					return
				}
				s.OSD(1)
				s.PoolByName("one")
			}
		}()
	}
	for range 4 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			cur := s
			for epoch := uint32(11); epoch < 60; epoch++ {
				in := newInc(epoch)
				in.weight = map[int32]uint32{1: epoch}
				in.state = map[int32]uint32{2: 0}
				in.pools = map[int64][]byte{1: replicated(epoch).encode()}
				in.pgTemp = map[placement.PG][]placement.OSD{pg: {0}}
				next, err := cur.Apply(in.encode(), in.id)
				if err != nil {
					t.Error(err)
					return
				}
				cur = next
			}
		}()
	}
	writers.Wait()
	close(stop)
	readers.Wait()
}
