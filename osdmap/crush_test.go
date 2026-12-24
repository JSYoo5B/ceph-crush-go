package osdmap

import (
	"encoding/binary"
	"errors"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
)

// encoder writes little-endian test input. Integers use the width of their
// type, slices are written element by element.
type encoder struct{ b []byte }

func (e *encoder) put(values ...any) *encoder {
	for _, v := range values {
		var err error
		if e.b, err = binary.Append(e.b, binary.LittleEndian, v); err != nil {
			panic(err)
		}
	}
	return e
}

func (e *encoder) str(s string) *encoder { return e.put(uint32(len(s)), []byte(s)) }

// Ends of the optional sections in the output of sampleCRUSH.
type sampleEnds struct {
	names, tries, descend, varyR, straw, algs, stable, classes, args int
}

// sampleCRUSH encodes one bucket of each algorithm, a missing bucket and
// rule, and every optional section. The stored list sums, tree nodes and
// straws deliberately differ from what the item weights would give.
func sampleCRUSH() ([]byte, sampleEnds) {
	var e encoder
	var ends sampleEnds
	bucket := func(index int, alg crush.Algorithm, items ...int32) {
		e.put(uint32(alg), int32(-1-index), uint16(1), uint8(alg), uint8(0), uint32(0), uint32(len(items)), items)
	}
	e.put(uint32(crushMagic), int32(7), uint32(2), int32(99))
	bucket(0, crush.Uniform, 0, 1)
	e.put(uint32(0x10000))
	bucket(1, crush.List, 2, 3)
	e.put([]uint32{10, 11, 20, 21})
	e.put(uint32(0)) // no bucket -3
	bucket(3, crush.Tree, 4, 5)
	e.put(uint8(4), []uint32{0, 30, 77, 40})
	bucket(4, crush.Straw, 6, 7)
	e.put([]uint32{50, 51, 60, 61})
	bucket(5, crush.Straw2, 8, 9)
	e.put([]uint32{70, 80})
	e.put(uint32(crush.Straw2), int32(-7), uint16(2), uint8(crush.Straw2), uint8(0), uint32(0), uint32(1), int32(-6), uint32(150))

	e.put(uint32(0)) // no rule 0
	e.put(uint32(1), uint32(3), uint8(1), uint8(crush.Replicated), uint8(1), uint8(100))
	e.put([]int32{int32(crush.OpTake), -7, 0, int32(crush.OpChooseLeafFirstN), 0, 1, int32(crush.OpEmit), 0, 0})

	e.put(uint32(2), int32(0)).str("osd").put(int32(1)).str("host")
	e.put(uint32(1), int64(7)).str("dev") // 64-bit ID
	e.put(uint32(1), int32(1)).str("rule")
	ends.names = len(e.b)
	e.put(uint32(3), uint32(4), uint32(40))
	ends.tries = len(e.b)
	e.put(uint32(1))
	ends.descend = len(e.b)
	e.put(uint8(2))
	ends.varyR = len(e.b)
	e.put(uint8(1))
	ends.straw = len(e.b)
	e.put(uint32(0x3e))
	ends.algs = len(e.b)
	e.put(uint8(1))
	ends.stable = len(e.b)
	e.put(uint32(1), int32(0), int32(0))                        // device class
	e.put(uint32(1), int32(0)).str("ssd")                       // class name
	e.put(uint32(1), int32(-7), uint32(1), int32(0), int32(-6)) // shadow bucket
	ends.classes = len(e.b)
	e.put(uint32(1), int64(-1), uint32(1))
	e.put(uint32(5), uint32(2), uint32(2), []uint32{1, 2}, uint32(2), []uint32{3, 4}, uint32(2), []int32{-8, -9})
	ends.args = len(e.b)
	e.put(uint32(7), uint32(9))
	return e.b, ends
}

func mustSpec(t *testing.T, data []byte) crush.Spec {
	t.Helper()
	r := newReader("crush", data)
	spec := readCRUSH(r)
	if r.err() != nil {
		t.Fatal(r.err())
	}
	if _, err := DecodeCRUSH(data); err != nil {
		t.Fatal(err)
	}
	return spec
}

func TestDecodeCRUSHStoredValues(t *testing.T) {
	data, _ := sampleCRUSH()
	got := mustSpec(t, data)
	want := crush.Spec{
		MaxDevices: 10, // above the highest device in a bucket, not the stored 99
		Buckets: []crush.Bucket{
			{ID: -1, Type: 1, Algorithm: crush.Uniform, Items: []crush.ItemID{0, 1}, Weights: []uint32{0x10000, 0x10000}},
			{ID: -2, Type: 1, Algorithm: crush.List, Items: []crush.ItemID{2, 3}, Weights: []uint32{10, 20}, ListSums: []uint32{11, 21}},
			{ID: -4, Type: 1, Algorithm: crush.Tree, Items: []crush.ItemID{4, 5}, Weights: []uint32{30, 40}, TreeNodeWeights: []uint32{0, 30, 77, 40}},
			{ID: -5, Type: 1, Algorithm: crush.Straw, Items: []crush.ItemID{6, 7}, Weights: []uint32{50, 60}, StrawValues: []uint32{51, 61}},
			{ID: -6, Type: 1, Algorithm: crush.Straw2, Items: []crush.ItemID{8, 9}, Weights: []uint32{70, 80}},
			{ID: -7, Type: 2, Algorithm: crush.Straw2, Items: []crush.ItemID{-6}, Weights: []uint32{150}},
		},
		Rules: []crush.Rule{{ID: 1, Type: crush.Replicated, Steps: []crush.Step{
			{Op: crush.OpTake, Arg1: -7}, {Op: crush.OpChooseLeafFirstN, Arg2: 1}, {Op: crush.OpEmit},
		}}},
		Tunables: crush.Tunables{
			ChooseLocalTries: 3, ChooseLocalFallbackTries: 4, ChooseTotalTries: 40,
			ChooseLeafDescendOnce: 1, ChooseLeafVaryR: 2, ChooseLeafStable: 1,
			StrawCalcVersion: 1, AllowedBucketAlgs: 0x3e, MSRDescents: 7, MSRCollisionTries: 9,
		},
		ChooseArgs: []crush.ChooseArgSet{{Index: -1, Buckets: []crush.ChooseArg{
			{Bucket: -6, IDs: []crush.ItemID{-8, -9}, WeightSets: [][]uint32{{1, 2}, {3, 4}}},
		}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

// Older maps end after any of the optional sections. Every other cut is a
// truncation.
func TestDecodeCRUSHOptionalSections(t *testing.T) {
	data, ends := sampleCRUSH()
	want := map[int]crush.Tunables{}
	tun := crush.Tunables{
		ChooseLocalTries: 2, ChooseLocalFallbackTries: 5, ChooseTotalTries: 19,
		AllowedBucketAlgs: 0x16, MSRDescents: 100, MSRCollisionTries: 100,
	}
	want[ends.names] = tun
	tun.ChooseLocalTries, tun.ChooseLocalFallbackTries, tun.ChooseTotalTries = 3, 4, 40
	want[ends.tries] = tun
	tun.ChooseLeafDescendOnce = 1
	want[ends.descend] = tun
	tun.ChooseLeafVaryR = 2
	want[ends.varyR] = tun
	tun.StrawCalcVersion = 1
	want[ends.straw] = tun
	tun.AllowedBucketAlgs = 0x3e
	want[ends.algs] = tun
	tun.ChooseLeafStable = 1
	want[ends.stable], want[ends.classes], want[ends.args] = tun, tun, tun
	for n := range data {
		m, err := DecodeCRUSH(data[:n])
		if tunables, ok := want[n]; ok {
			if err != nil {
				t.Errorf("map ending at byte %d: %v", n, err)
			} else if m.Tunables() != tunables {
				t.Errorf("map ending at byte %d: tunables %+v, want %+v", n, m.Tunables(), tunables)
			}
			continue
		}
		if !errors.Is(err, ErrCorrupt) || m != nil {
			t.Errorf("map cut at byte %d: got %v, want ErrCorrupt", n, err)
		}
	}
}

func TestDecodeCRUSHRefusals(t *testing.T) {
	sample, ends := sampleCRUSH()
	const firstBucket = 16
	edit := func(at int, values ...any) []byte {
		out := slices.Clone(sample)
		copy(out[at:], (&encoder{}).put(values...).b)
		return out
	}
	args := func(values ...any) []byte {
		e := encoder{b: slices.Clone(sample[:ends.classes])}
		return e.put(values...).b
	}
	for name, c := range map[string]struct {
		data []byte
		want error
	}{
		"empty":                 {nil, ErrCorrupt},
		"magic":                 {edit(0, uint32(1)), ErrCorrupt},
		"negative bucket count": {edit(4, int32(-1)), ErrCorrupt},
		"huge rule count":       {edit(8, uint32(1<<31)), ErrCorrupt},
		"unknown algorithm":     {edit(firstBucket, uint32(6), int32(-1), uint16(1), uint8(6)), crush.ErrUnsupported},
		"algorithm mismatch":    {edit(firstBucket, uint32(5)), ErrCorrupt},
		"bucket ID":             {edit(firstBucket+4, int32(-2)), ErrCorrupt},
		"bucket type":           {edit(firstBucket+8, uint16(0)), crush.ErrInvalidInput},
		"bucket hash":           {edit(firstBucket+11, uint8(1)), crush.ErrUnsupported},
		"bucket size":           {edit(firstBucket+16, uint32(1<<30)), ErrCorrupt},
		"none item":             {edit(firstBucket+20, int32(crush.None)), ErrCorrupt},
		"missing child":         {edit(firstBucket+20, int32(-3)), crush.ErrInvalidInput},
		"trailing data":         {append(slices.Clone(sample), 0), crush.ErrUnsupported},
		"args bucket index":     {args(uint32(1), int64(0), uint32(1), uint32(7), uint32(0), uint32(0)), ErrCorrupt},
		"args ID count":         {args(uint32(1), int64(0), uint32(1), uint32(5), uint32(0), uint32(1), int32(1)), ErrCorrupt},
		"args for no bucket":    {args(uint32(1), int64(0), uint32(1), uint32(2), uint32(0), uint32(1), int32(1)), ErrCorrupt},
		"args repeated index":   {args(uint32(2), int64(0), uint32(0), int64(0), uint32(0)), crush.ErrInvalidInput},
		"args set count":        {args(uint32(1 << 31)), ErrCorrupt},
	} {
		t.Run(name, func(t *testing.T) {
			m, err := DecodeCRUSH(c.data)
			if !errors.Is(err, c.want) || m != nil {
				t.Errorf("got %v, want %v", err, c.want)
			}
		})
	}
}

func TestDecodeCRUSHRuleset(t *testing.T) {
	var e encoder
	e.put(uint32(crushMagic), int32(0), uint32(1), int32(0))
	e.put(uint32(1), uint32(0), uint8(3), uint8(1), uint16(0), [3]uint32{})
	if _, err := DecodeCRUSH(e.b); !errors.Is(err, crush.ErrUnsupported) {
		t.Errorf("got %v, want ErrUnsupported", err)
	}
}

// Stock Ceph corrects choose_args that no longer match the buckets.
func TestDecodeCRUSHRepairsChooseArgs(t *testing.T) {
	sample, ends := sampleCRUSH()
	e := encoder{b: slices.Clone(sample[:ends.classes])}
	e.put(uint32(1), int64(4), uint32(4))
	e.put(uint32(0), uint32(1), uint32(2), []uint32{1, 2}, uint32(0))                // uniform: dropped
	e.put(uint32(2), uint32(1), uint32(1), uint32(1), uint32(0))                     // missing: dropped
	e.put(uint32(5), uint32(1), uint32(1), uint32(6), uint32(0))                     // short: extended
	e.put(uint32(6), uint32(1), uint32(3), []uint32{7, 8, 9}, uint32(1), int32(-20)) // long: cut
	got := mustSpec(t, e.b).ChooseArgs
	want := []crush.ChooseArgSet{{Index: 4, Buckets: []crush.ChooseArg{
		{Bucket: -6, WeightSets: [][]uint32{{6, 0}}},
		{Bucket: -7, WeightSets: [][]uint32{{7}}, IDs: []crush.ItemID{-20}},
	}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}

	// A bucket with another number of positions is left alone and refused.
	e = encoder{b: slices.Clone(sample[:ends.classes])}
	e.put(uint32(1), int64(4), uint32(2))
	e.put(uint32(0), uint32(1), uint32(0), uint32(0))
	e.put(uint32(5), uint32(2), uint32(1), uint32(6), uint32(1), uint32(6), uint32(0))
	if _, err := DecodeCRUSH(e.b); !errors.Is(err, crush.ErrInvalidInput) {
		t.Errorf("got %v, want ErrInvalidInput", err)
	}
}

// Empty choose_args sets cost 12 bytes each but need a slot per bucket.
func TestDecodeCRUSHBoundsChooseArgs(t *testing.T) {
	const buckets, sets = 1 << 16, 1 << 10
	var e encoder
	e.put(uint32(crushMagic), int32(buckets), uint32(0), int32(0), make([]uint32, buckets))
	e.put([3]uint32{}, [4]uint32{}, uint8(0), uint8(0), uint32(0), uint8(0), [3]uint32{})
	e.put(uint32(sets))
	for i := range sets {
		e.put(int64(i), uint32(0))
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := DecodeCRUSH(e.b)
	runtime.ReadMemStats(&after)
	if !errors.Is(err, crush.ErrUnsupported) {
		t.Errorf("got %v, want ErrUnsupported", err)
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 8<<20 {
		t.Errorf("allocated %d bytes for %d bytes of input", n, len(e.b))
	}
}

func TestDecodeCRUSHDoesNotRetainInput(t *testing.T) {
	data, _ := sampleCRUSH()
	want, err := DecodeCRUSH(slices.Clone(data))
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeCRUSH(data)
	if err != nil {
		t.Fatal(err)
	}
	clear(data)
	if !reflect.DeepEqual(got, want) {
		t.Error("changing the input changed the decoded map")
	}
}

func TestReaderSection(t *testing.T) {
	r := newReader("outer", []byte{9, 2, 3, 0, 0, 0, 7, 8, 8, 5})
	v, body := r.section("inner", 2)
	if got := body.u8(); v != 9 || got != 7 || r.u8() != 5 || r.err() != nil {
		t.Fatalf("version %d, body %d, error %v", v, got, r.err())
	}
	if body.u32(); !errors.Is(r.err(), ErrCorrupt) {
		t.Errorf("reading past the body: %v, want ErrCorrupt in the outer reader", r.err())
	}
	if r.u8() != 0 || r.remaining() != 0 {
		t.Error("reader continues after an error")
	}
	r = newReader("outer", []byte{9, 3, 0, 0, 0, 0})
	if r.section("inner", 2); !errors.Is(r.err(), crush.ErrUnsupported) {
		t.Errorf("newer compat version: %v, want ErrUnsupported", r.err())
	}
}
