package osdmap

import (
	"fmt"

	"github.com/JSYoo5B/ceph-crush-go/crush"
)

// The CRUSH layout and the handling of older maps were determined from
// CrushWrapper encode and decode in src/crush/CrushWrapper.cc and
// crush_finalize in src/crush/builder.c at the pinned Squid, Tentacle and
// Umbrella commits, which agree. The Go implementation is independent.

const crushMagic = 0x00010000

// maxChooseArgCells bounds the entries created for choose_args beyond those
// present in the input. Each set needs one slot per bucket index, even when
// it overrides nothing, so small inputs could otherwise demand large maps.
const maxChooseArgCells = 1 << 24

// Tunables of a map that ends before they are stored. MSR tunables were
// appended last and have their own defaults.
const (
	legacyLocalTries         = 2
	legacyLocalFallbackTries = 5
	legacyTotalTries         = 19
	legacyAlgorithms         = 1<<crush.Uniform | 1<<crush.List | 1<<crush.Straw
	defaultMSRTries          = 100
)

// DecodeCRUSH decodes a complete binary CRUSH map, such as the output of
// crushtool or the map embedded in an OSDMap. It does not retain data.
//
// Stored list sums, tree node weights and straw values are kept as they are.
// Maps written before a tunable existed receive the value stock Ceph assumes
// for them. The device limit is one above the highest device in a bucket,
// as in stock Ceph, which ignores the stored limit. Names and device classes
// are checked for structure and dropped.
//
// Truncated or inconsistent data wraps ErrCorrupt. Unknown bucket
// algorithms, encodings too old for the supported releases and data after
// the last known section wrap crush.ErrUnsupported. An intact map that
// crush.NewMap refuses returns its *crush.InputError, wrapped.
func DecodeCRUSH(data []byte) (*crush.Map, error) {
	r := newReader("crush", data)
	spec := readCRUSH(r)
	if err := r.err(); err != nil {
		return nil, err
	}
	m, err := crush.NewMap(spec)
	if err != nil {
		return nil, fmt.Errorf("osdmap: CRUSH map: %w", err)
	}
	return m, nil
}

func readCRUSH(r *reader) crush.Spec {
	var spec crush.Spec
	if magic := r.u32(); magic != crushMagic {
		r.fail(corrupt(r.field, "magic %#x", magic))
		return spec
	}
	maxBuckets, maxRules := r.u32(), r.u32()
	r.u32() // max_devices, recomputed below

	// An absent bucket or rule still occupies a four-byte marker.
	buckets := make([]*crush.Bucket, r.length(maxBuckets, 4))
	for i := range buckets {
		if r.err() != nil {
			return spec
		}
		if b := readBucket(r, i); b != nil {
			buckets[i] = b
			spec.Buckets = append(spec.Buckets, *b)
			for _, item := range b.Items {
				if item == crush.None {
					r.fail(corrupt(r.field, "bucket %d contains the none item", b.ID))
				}
				if int32(item) >= spec.MaxDevices {
					spec.MaxDevices = int32(item) + 1
				}
			}
		}
	}
	for i := range r.length(maxRules, 4) {
		if r.err() != nil {
			return spec
		}
		if r.u32() != 0 {
			spec.Rules = append(spec.Rules, readRule(r, i))
		}
	}
	for range 3 { // type, item and rule names
		skipNames(r)
	}
	spec.Tunables = readTunables(r)
	if r.remaining() > 0 {
		skipClasses(r)
	}
	if r.remaining() > 0 {
		spec.ChooseArgs = readChooseArgs(r, buckets)
	}
	if r.remaining() > 0 {
		spec.Tunables.MSRDescents = r.u32()
		spec.Tunables.MSRCollisionTries = r.u32()
	}
	if n := r.remaining(); n > 0 {
		r.fail(unsupported(r.field, "%d bytes after the last known section", n))
	}
	return spec
}

func readBucket(r *reader, index int) *crush.Bucket {
	present := r.u32()
	if present == 0 {
		return nil
	}
	b := &crush.Bucket{ID: crush.ItemID(r.i32()), Type: r.u16()}
	b.Algorithm = crush.Algorithm(r.u8())
	b.Hash = crush.HashKind(r.u8())
	r.u32() // total weight
	n := r.count(4)
	if r.err() != nil {
		return nil
	}
	if int64(b.ID) != -1-int64(index) || present != uint32(b.Algorithm) {
		r.fail(corrupt(r.field, "bucket at index %d has ID %d and algorithm %d, marked %d", index, b.ID, b.Algorithm, present))
		return nil
	}
	if n > 0 {
		b.Items = make([]crush.ItemID, n)
	}
	for i := range b.Items {
		b.Items[i] = crush.ItemID(r.i32())
	}
	switch b.Algorithm {
	case crush.Uniform:
		w := r.u32()
		b.Weights = zeros(n)
		for i := range b.Weights {
			b.Weights[i] = w
		}
	case crush.List:
		b.Weights, b.ListSums = readPairs(r, n)
	case crush.Tree:
		b.TreeNodeWeights = readWords(r, uint32(r.u8()))
		if n > 0 && 2*n-1 >= len(b.TreeNodeWeights) {
			r.fail(corrupt(r.field, "bucket %d has %d tree nodes for %d items", b.ID, len(b.TreeNodeWeights), n))
			return nil
		}
		b.Weights = zeros(n)
		for i := range b.Weights {
			b.Weights[i] = b.TreeNodeWeights[2*i+1]
		}
	case crush.Straw:
		b.Weights, b.StrawValues = readPairs(r, n)
	case crush.Straw2:
		b.Weights = readWords(r, uint32(n))
	default:
		// The length of an unknown bucket is not known either.
		r.fail(unsupported(r.field, "bucket %d uses algorithm %d", b.ID, b.Algorithm))
	}
	return b
}

// zeros returns nil for n of zero, the form crush.Spec uses for unused data.
func zeros(n int) []uint32 {
	if n == 0 {
		return nil
	}
	return make([]uint32, n)
}

func readWords(r *reader, n uint32) []uint32 {
	out := zeros(r.length(n, 4))
	for i := range out {
		out[i] = r.u32()
	}
	return out
}

func readPairs(r *reader, n int) (first, second []uint32) {
	n = r.length(uint32(n), 8)
	first, second = zeros(n), zeros(n)
	for i := range first {
		first[i], second[i] = r.u32(), r.u32()
	}
	return first, second
}

func readRule(r *reader, id int) crush.Rule {
	n := r.u32()
	ruleset := r.u8()
	rule := crush.Rule{ID: crush.RuleID(id), Type: crush.RuleType(r.u8())}
	r.u16() // obsolete size limits
	if r.err() == nil && int(ruleset) != id {
		r.fail(unsupported(r.field, "rule %d belongs to ruleset %d; the encoding is too old", id, ruleset))
	}
	if n := r.length(n, 12); n > 0 {
		rule.Steps = make([]crush.Step, n)
	}
	for i := range rule.Steps {
		rule.Steps[i] = crush.Step{Op: crush.Op(r.u32()), Arg1: r.i32(), Arg2: r.i32()}
	}
	return rule
}

// skipNames skips a map from numeric ID to name. Some old maps stored the ID
// in 64 bits. Names are not empty, so a zero length is the upper half of
// such a non-negative ID and the real length follows.
func skipNames(r *reader) {
	for range r.count(8) {
		r.u32()
		n := r.u32()
		if n == 0 {
			n = r.u32()
		}
		r.bytes(r.length(n, 1))
		if r.err() != nil {
			return
		}
	}
}

// readTunables reads the tunables up to the point where the map ends. They
// were appended over several releases.
func readTunables(r *reader) crush.Tunables {
	t := crush.Tunables{
		ChooseLocalTries:         legacyLocalTries,
		ChooseLocalFallbackTries: legacyLocalFallbackTries,
		ChooseTotalTries:         legacyTotalTries,
		AllowedBucketAlgs:        legacyAlgorithms,
		MSRDescents:              defaultMSRTries,
		MSRCollisionTries:        defaultMSRTries,
	}
	if r.remaining() > 0 {
		t.ChooseLocalTries = r.u32()
		t.ChooseLocalFallbackTries = r.u32()
		t.ChooseTotalTries = r.u32()
	}
	if r.remaining() > 0 {
		t.ChooseLeafDescendOnce = r.u32()
	}
	if r.remaining() > 0 {
		t.ChooseLeafVaryR = r.u8()
	}
	if r.remaining() > 0 {
		t.StrawCalcVersion = r.u8()
	}
	if r.remaining() > 0 {
		t.AllowedBucketAlgs = r.u32()
	}
	if r.remaining() > 0 {
		t.ChooseLeafStable = r.u8()
	}
	return t
}

// skipClasses skips the class of each device, the class names and the shadow
// bucket of each bucket and class. Shadow buckets are ordinary buckets that
// rules name directly, so placement does not need the association.
func skipClasses(r *reader) {
	r.bytes(8 * r.count(8))
	for range r.count(8) {
		r.u32()
		r.blob()
		if r.err() != nil {
			return
		}
	}
	for range r.count(8) {
		r.u32()
		r.bytes(8 * r.count(8))
		if r.err() != nil {
			return
		}
	}
}

func readChooseArgs(r *reader, buckets []*crush.Bucket) []crush.ChooseArgSet {
	budget := maxChooseArgCells
	var sets []crush.ChooseArgSet
	for range r.count(12) {
		set := crush.ChooseArgSet{Index: r.i64()}
		if budget -= len(buckets); budget < 0 {
			r.fail(unsupported(r.field, "choose_args need more than %d entries", maxChooseArgCells))
		}
		for range r.count(12) {
			index := r.u32()
			if r.err() == nil && uint64(index) >= uint64(len(buckets)) {
				r.fail(corrupt(r.field, "choose_args for bucket index %d of %d", index, len(buckets)))
			}
			arg := crush.ChooseArg{Bucket: crush.ItemID(-1 - int64(index))}
			for range r.count(4) {
				arg.WeightSets = append(arg.WeightSets, readWords(r, r.u32()))
				if r.err() != nil {
					return nil
				}
			}
			ids := readWords(r, r.u32())
			if r.err() != nil {
				return nil
			}
			if b := buckets[index]; len(ids) > 0 && (b == nil || len(ids) != len(b.Items)) {
				r.fail(corrupt(r.field, "choose_args for bucket %d have %d IDs", arg.Bucket, len(ids)))
			}
			for _, id := range ids {
				arg.IDs = append(arg.IDs, crush.ItemID(int32(id)))
			}
			set.Buckets = append(set.Buckets, arg)
		}
		if r.err() != nil {
			return nil
		}
		repairChooseArgs(r, &set, buckets, &budget)
		sets = append(sets, set)
	}
	return sets
}

// repairChooseArgs applies the corrections stock Ceph makes to maps from
// releases that left stale choose_args behind. It drops overrides of missing
// buckets and of buckets other than straw2, then cuts or zero-extends weight
// sets whose length differs from the bucket. The extension applies only to
// buckets with as many positions as the first overridden bucket. For the
// rest crush.NewMap refuses a wrong length, which has no defined result.
func repairChooseArgs(r *reader, set *crush.ChooseArgSet, buckets []*crush.Bucket, budget *int) {
	positions, first := 0, len(buckets)
	for _, a := range set.Buckets {
		if index := int(-1 - a.Bucket); len(a.WeightSets) > 0 && index < first {
			positions, first = len(a.WeightSets), index
		}
	}
	kept := set.Buckets[:0]
	for _, a := range set.Buckets {
		b := buckets[-1-a.Bucket]
		if b == nil || b.Algorithm != crush.Straw2 {
			continue
		}
		if len(a.WeightSets) == positions {
			for p, w := range a.WeightSets {
				n := len(b.Items)
				if len(w) >= n {
					a.WeightSets[p] = w[:n]
					continue
				}
				if *budget -= n; *budget < 0 {
					r.fail(unsupported(r.field, "choose_args need more than %d entries", maxChooseArgCells))
					return
				}
				a.WeightSets[p] = append(w, make([]uint32, n-len(w))...)
			}
		}
		kept = append(kept, a)
	}
	set.Buckets = kept
}
