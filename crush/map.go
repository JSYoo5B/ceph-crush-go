package crush

import (
	"fmt"
	"slices"
)

// Execution limits bound work and memory per call. Exceeding a limit
// returns an error wrapping ErrUnsupported.
const (
	// MaxResultSize is the largest result size Map.Execute accepts.
	MaxResultSize = 1024
	// MaxTries bounds every retry count: the choose_total_tries,
	// choose_local_tries, choose_local_fallback_tries, msr_descents and
	// msr_collision_tries tunables and the rule steps that set them.
	MaxTries = 1 << 16
	// maxVaryR is the largest chooseleaf_vary_r value with a defined stock
	// result; larger values shift a 32-bit value by 32 bits or more.
	maxVaryR = 32
	// maxBuckets is the exclusive upper bound for bucket index -1-ID.
	maxBuckets = 1 << 20
	// maxTreeNodes is the largest tree node count the map encoding can
	// store (the count is an 8-bit field and a power of two).
	maxTreeNodes = 128
)

// Map is a validated CRUSH map. It is immutable and safe for concurrent use.
type Map struct {
	maxDevices int32
	buckets    []*bucket // at bucket index -1-ID; nil where no bucket exists
	rules      map[RuleID]*rule
	tunables   Tunables
	chooseArgs map[int64][]*chooseArg // per bucket index
}

type bucket struct {
	id      ItemID
	index   int
	typ     uint16
	alg     Algorithm
	items   []ItemID
	weights []uint32
	sums    []uint32 // list
	nodes   []uint32 // tree
	straws  []uint32 // straw
}

func (b *bucket) field() string { return fmt.Sprintf("bucket %d", b.id) }

type rule struct {
	id    RuleID
	typ   RuleType
	steps []Step
}

type chooseArg struct {
	ids        []ItemID
	weightSets [][]uint32
}

// NewMap validates spec and copies its data into an immutable Map.
// The caller may modify the input after the call returns.
//
// On failure NewMap returns nil and an *InputError. Invalid IDs, missing
// references, cycles and inconsistent array lengths wrap ErrInvalidInput.
// Unknown algorithms, unsupported steps or MSR layouts, and settings
// outside execution limits wrap ErrUnsupported.
//
// Validation does not execute rules. A particular input can still fail
// in Map.Execute or produce fewer items than requested.
func NewMap(spec Spec) (*Map, error) {
	if spec.MaxDevices < 0 || spec.MaxDevices >= int32(undefinedItem) {
		return nil, invalid("max_devices", fmt.Sprintf("%d is out of range", spec.MaxDevices))
	}
	m := &Map{
		maxDevices: spec.MaxDevices,
		rules:      make(map[RuleID]*rule, len(spec.Rules)),
		chooseArgs: make(map[int64][]*chooseArg, len(spec.ChooseArgs)),
	}
	if err := m.setTunables(spec.Tunables); err != nil {
		return nil, err
	}
	if err := m.setBuckets(spec.Buckets); err != nil {
		return nil, err
	}
	for i, r := range spec.Rules {
		if err := m.addRule(fmt.Sprintf("rules[%d]", i), r); err != nil {
			return nil, err
		}
	}
	for i, set := range spec.ChooseArgs {
		if err := m.addChooseArgs(fmt.Sprintf("choose_args[%d]", i), set); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// MaxDevices returns the exclusive upper bound for device IDs.
func (m *Map) MaxDevices() int32 { return m.maxDevices }

// Tunables returns a copy of the map-wide settings before rule overrides.
func (m *Map) Tunables() Tunables { return m.tunables }

// RuleType returns the type of the rule with the given ID and whether the
// rule exists.
func (m *Map) RuleType(id RuleID) (RuleType, bool) {
	r, ok := m.rules[id]
	if !ok {
		return 0, false
	}
	return r.typ, true
}

func (m *Map) setTunables(t Tunables) error {
	for _, v := range []struct {
		name  string
		value uint32
	}{
		{"choose_local_tries", t.ChooseLocalTries},
		{"choose_local_fallback_tries", t.ChooseLocalFallbackTries},
		{"choose_total_tries", t.ChooseTotalTries},
		{"msr_descents", t.MSRDescents},
		{"msr_collision_tries", t.MSRCollisionTries},
	} {
		if v.value > MaxTries {
			return unsupported("tunables."+v.name, fmt.Sprintf("%d exceeds %d", v.value, MaxTries))
		}
	}
	if t.ChooseLeafVaryR > maxVaryR {
		return unsupported("tunables.chooseleaf_vary_r", fmt.Sprintf("%d exceeds %d", t.ChooseLeafVaryR, maxVaryR))
	}
	if t.StrawCalcVersion > 1 {
		return unsupported("tunables.straw_calc_version", fmt.Sprintf("%d is not defined", t.StrawCalcVersion))
	}
	const defined = 1<<Uniform | 1<<List | 1<<Tree | 1<<Straw | 1<<Straw2
	if t.AllowedBucketAlgs&^defined != 0 {
		return unsupported("tunables.allowed_bucket_algs", fmt.Sprintf("%#x has undefined bits", t.AllowedBucketAlgs))
	}
	m.tunables = t
	return nil
}

func (m *Map) addChooseArgs(field string, set ChooseArgSet) error {
	if _, dup := m.chooseArgs[set.Index]; dup {
		return invalid(field+".index", fmt.Sprintf("duplicate choose_args index %d", set.Index))
	}
	args := make([]*chooseArg, len(m.buckets))
	for i, a := range set.Buckets {
		b := m.bucketByID(a.Bucket)
		if b == nil {
			return invalid(fmt.Sprintf("%s.buckets[%d].bucket", field, i), fmt.Sprintf("bucket %d does not exist", a.Bucket))
		}
		if args[b.index] != nil {
			return invalid(fmt.Sprintf("%s.buckets[%d].bucket", field, i), fmt.Sprintf("duplicate entry for bucket %d", a.Bucket))
		}
		arg, err := newChooseArg(a, len(b.items))
		if err != nil {
			return within(fmt.Sprintf("%s.buckets[%d]", field, i), err)
		}
		args[b.index] = arg
	}
	m.chooseArgs[set.Index] = args
	return nil
}

// newChooseArg checks and copies the replacement values of a bucket with n
// items. Its errors name fields relative to the entry.
func newChooseArg(a ChooseArg, n int) (*chooseArg, error) {
	if len(a.IDs) != 0 && len(a.IDs) != n {
		return nil, invalid(".ids", fmt.Sprintf("%d IDs for %d items", len(a.IDs), n))
	}
	arg := &chooseArg{}
	if len(a.IDs) != 0 {
		arg.ids = slices.Clone(a.IDs)
	}
	for p, ws := range a.WeightSets {
		if len(ws) != n {
			return nil, invalid(fmt.Sprintf(".weight_sets[%d]", p), fmt.Sprintf("%d weights for %d items", len(ws), n))
		}
		arg.weightSets = append(arg.weightSets, slices.Clone(ws))
	}
	return arg, nil
}
