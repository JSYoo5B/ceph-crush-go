package convert

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/internal/bucketdata"
)

// CRUSHMap pairs a decoded Spec with the device membership needed to
// reproduce the default weights used by crushtool.
type CRUSHMap struct {
	Spec crush.Spec
	// InBucket reports, for every device ID below Spec.MaxDevices, whether
	// some bucket holds that device. crushtool --test gives such devices the
	// weight 0x10000 and all others 0.
	InBucket []bool
}

type crushDump struct {
	Devices []struct {
		ID int32 `json:"id"`
	} `json:"devices"`
	Types []struct {
		TypeID int32  `json:"type_id"`
		Name   string `json:"name"`
	} `json:"types"`
	Buckets []struct {
		ID     int32   `json:"id"`
		TypeID *uint16 `json:"type_id"`
		Alg    string  `json:"alg"`
		Hash   string  `json:"hash"`
		Items  []struct {
			ID     int32   `json:"id"`
			Weight *uint32 `json:"weight"`
			Pos    int     `json:"pos"`
		} `json:"items"`
	} `json:"buckets"`
	Rules []struct {
		RuleID *int32                       `json:"rule_id"`
		Type   *uint8                       `json:"type"`
		Steps  []map[string]json.RawMessage `json:"steps"`
	} `json:"rules"`
	Tunables   map[string]json.RawMessage `json:"tunables"`
	ChooseArgs map[string][]struct {
		BucketID  int32       `json:"bucket_id"`
		WeightSet [][]float64 `json:"weight_set"`
		IDs       []int32     `json:"ids"`
	} `json:"choose_args"`
}

var algorithms = map[string]crush.Algorithm{
	"uniform": crush.Uniform,
	"list":    crush.List,
	"tree":    crush.Tree,
	"straw":   crush.Straw,
	"straw2":  crush.Straw2,
}

var namedOps = map[string]crush.Op{
	"noop":                    crush.OpNoop,
	"take":                    crush.OpTake,
	"emit":                    crush.OpEmit,
	"choose_firstn":           crush.OpChooseFirstN,
	"choose_indep":            crush.OpChooseIndep,
	"chooseleaf_firstn":       crush.OpChooseLeafFirstN,
	"chooseleaf_indep":        crush.OpChooseLeafIndep,
	"choosemsr":               crush.OpChooseMSR,
	"set_choose_tries":        crush.OpSetChooseTries,
	"set_chooseleaf_tries":    crush.OpSetChooseLeafTries,
	"set_msr_descents":        crush.OpSetMSRDescents,
	"set_msr_collision_tries": crush.OpSetMSRCollisionTries,
}

// CRUSH converts a stock CRUSH JSON dump into caller-owned inputs.
// MaxDevices is one above the largest device ID in the device or bucket
// lists. Conversion rejects unknown algorithms, malformed steps and
// inexact weights. Use crush.NewMap to validate the resulting Spec.
//
// Classic maps without either MSR tunable use the legacy defaults.
// JSON omits list sums, tree nodes and straw lengths. CRUSH derives them
// from item weights and the current tunables. Use CRUSHStored for an
// existing map whose stored values may differ.
func CRUSH(raw []byte) (CRUSHMap, error) {
	var d crushDump
	if err := json.Unmarshal(raw, &d); err != nil {
		return CRUSHMap{}, fmt.Errorf("crush dump: %w", err)
	}
	var out CRUSHMap
	var err error
	if out.Spec.Tunables, err = d.tunables(); err != nil {
		return CRUSHMap{}, err
	}
	maxID := int32(-1)
	for _, dev := range d.Devices {
		if dev.ID < 0 {
			return CRUSHMap{}, fmt.Errorf("crush dump: device ID %d", dev.ID)
		}
		maxID = max(maxID, dev.ID)
	}
	for _, b := range d.Buckets {
		for _, it := range b.Items {
			maxID = max(maxID, it.ID)
		}
	}
	out.Spec.MaxDevices = maxID + 1
	out.InBucket = make([]bool, out.Spec.MaxDevices)

	typeIDs := map[string]int32{}
	for _, ty := range d.Types {
		typeIDs[ty.Name] = ty.TypeID
	}
	for _, b := range d.Buckets {
		alg, ok := algorithms[b.Alg]
		if !ok {
			return CRUSHMap{}, fmt.Errorf("bucket %d: algorithm %q", b.ID, b.Alg)
		}
		if b.Hash != "rjenkins1" {
			return CRUSHMap{}, fmt.Errorf("bucket %d: hash %q", b.ID, b.Hash)
		}
		if b.TypeID == nil {
			return CRUSHMap{}, fmt.Errorf("bucket %d: no type_id", b.ID)
		}
		items := slices.Clone(b.Items)
		slices.SortStableFunc(items, func(x, y struct {
			ID     int32   `json:"id"`
			Weight *uint32 `json:"weight"`
			Pos    int     `json:"pos"`
		}) int {
			return x.Pos - y.Pos
		})
		nb := crush.Bucket{ID: crush.ItemID(b.ID), Type: *b.TypeID, Algorithm: alg, Hash: crush.RJenkins1}
		for i, it := range items {
			if it.Pos != i {
				return CRUSHMap{}, fmt.Errorf("bucket %d: item positions are not 0..%d", b.ID, len(items)-1)
			}
			if it.Weight == nil {
				return CRUSHMap{}, fmt.Errorf("bucket %d: item %d has no weight", b.ID, it.ID)
			}
			nb.Items = append(nb.Items, crush.ItemID(it.ID))
			nb.Weights = append(nb.Weights, *it.Weight)
			if it.ID >= 0 {
				out.InBucket[it.ID] = true
			}
		}
		switch alg {
		case crush.List:
			nb.ListSums, err = bucketdata.ListSums(nb.Weights)
		case crush.Tree:
			nb.TreeNodeWeights, err = bucketdata.TreeNodeWeights(nb.Weights)
		case crush.Straw:
			nb.StrawValues, err = bucketdata.StrawValues(nb.Weights, out.Spec.Tunables.StrawCalcVersion)
		}
		if err != nil {
			return CRUSHMap{}, fmt.Errorf("bucket %d: %w", b.ID, err)
		}
		out.Spec.Buckets = append(out.Spec.Buckets, nb)
	}
	for _, r := range d.Rules {
		if r.RuleID == nil || r.Type == nil {
			return CRUSHMap{}, fmt.Errorf("crush dump: rule without rule_id or type")
		}
		nr := crush.Rule{ID: crush.RuleID(*r.RuleID), Type: crush.RuleType(*r.Type)}
		for i, s := range r.Steps {
			st, err := step(s, typeIDs)
			if err != nil {
				return CRUSHMap{}, fmt.Errorf("rule %d step %d: %w", *r.RuleID, i, err)
			}
			nr.Steps = append(nr.Steps, st)
		}
		out.Spec.Rules = append(out.Spec.Rules, nr)
	}
	keys := make([]string, 0, len(d.ChooseArgs))
	for k := range d.ChooseArgs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, key := range keys {
		index, err := strconv.ParseInt(key, 10, 64)
		if err != nil {
			return CRUSHMap{}, fmt.Errorf("choose_args key %q: %w", key, err)
		}
		set := crush.ChooseArgSet{Index: index}
		for _, a := range d.ChooseArgs[key] {
			ca := crush.ChooseArg{Bucket: crush.ItemID(a.BucketID)}
			for _, id := range a.IDs {
				ca.IDs = append(ca.IDs, crush.ItemID(id))
			}
			for _, ws := range a.WeightSet {
				conv := make([]uint32, 0, len(ws))
				for _, f := range ws {
					w, err := Fixed(f)
					if err != nil {
						return CRUSHMap{}, fmt.Errorf("choose_args %s bucket %d: %w", key, a.BucketID, err)
					}
					conv = append(conv, w)
				}
				ca.WeightSets = append(ca.WeightSets, conv)
			}
			set.Buckets = append(set.Buckets, ca)
		}
		out.Spec.ChooseArgs = append(out.Spec.ChooseArgs, set)
	}
	return out, nil
}

func (d crushDump) tunables() (crush.Tunables, error) {
	m := d.Tunables
	var err error
	get := func(name string, limit uint64) uint32 {
		if err != nil {
			return 0
		}
		raw, ok := m[name]
		if !ok {
			err = fmt.Errorf("tunable %s missing", name)
			return 0
		}
		var v uint64
		if e := json.Unmarshal(raw, &v); e != nil || v > limit {
			err = fmt.Errorf("tunable %s: %s", name, raw)
			return 0
		}
		return uint32(v)
	}
	t := crush.Tunables{
		ChooseLocalTries:         get("choose_local_tries", math.MaxUint32),
		ChooseLocalFallbackTries: get("choose_local_fallback_tries", math.MaxUint32),
		ChooseTotalTries:         get("choose_total_tries", math.MaxUint32),
		ChooseLeafDescendOnce:    get("chooseleaf_descend_once", math.MaxUint32),
		ChooseLeafVaryR:          uint8(get("chooseleaf_vary_r", math.MaxUint8)),
		ChooseLeafStable:         uint8(get("chooseleaf_stable", math.MaxUint8)),
		StrawCalcVersion:         uint8(get("straw_calc_version", math.MaxUint8)),
		AllowedBucketAlgs:        get("allowed_bucket_algs", math.MaxUint32),
	}
	// Reef omits both fields. Use the binary decoder's legacy defaults only
	// for classic maps. A partial pair or an MSR rule needs both values.
	if m["msr_descents"] == nil && m["msr_collision_tries"] == nil {
		for _, r := range d.Rules {
			if r.Type != nil && (crush.RuleType(*r.Type) == crush.MSRFirstN || crush.RuleType(*r.Type) == crush.MSRIndep) {
				return t, fmt.Errorf("MSR rule without MSR tunables")
			}
		}
		t.MSRDescents, t.MSRCollisionTries = 100, 100
	} else {
		t.MSRDescents = get("msr_descents", math.MaxUint32)
		t.MSRCollisionTries = get("msr_collision_tries", math.MaxUint32)
	}
	return t, err
}

// Fixed converts a stock weight to unsigned 16.16 fixed point.
// It returns an error unless f is an exact multiple of 1/65536 in range.
// Pass the value printed in the dump, which may differ from the weight
// originally requested from the MON.
func Fixed(f float64) (uint32, error) {
	v := f * 0x10000
	if v != math.Trunc(v) || v < 0 || v > math.MaxUint32 {
		return 0, fmt.Errorf("weight %v is not a 16.16 value", f)
	}
	return uint32(v), nil
}

func step(s map[string]json.RawMessage, typeIDs map[string]int32) (crush.Step, error) {
	intField := func(name string) (int32, error) {
		var v int32
		if err := json.Unmarshal(s[name], &v); err != nil {
			return 0, fmt.Errorf("field %s: %w", name, err)
		}
		return v, nil
	}
	// Steps without a name in the dump format (the local tries, vary_r and
	// stable set steps) are printed numerically.
	if _, ok := s["opcode"]; ok {
		var st crush.Step
		op, err := intField("opcode")
		if err != nil {
			return crush.Step{}, err
		}
		st.Op = crush.Op(op)
		if st.Arg1, err = intField("arg1"); err != nil {
			return crush.Step{}, err
		}
		st.Arg2, err = intField("arg2")
		return st, err
	}
	var name string
	if err := json.Unmarshal(s["op"], &name); err != nil {
		return crush.Step{}, fmt.Errorf("op: %w", err)
	}
	op, ok := namedOps[name]
	if !ok {
		return crush.Step{}, fmt.Errorf("unknown op %q", name)
	}
	st := crush.Step{Op: op}
	var err error
	switch op {
	case crush.OpTake:
		st.Arg1, err = intField("item")
	case crush.OpChooseFirstN, crush.OpChooseIndep, crush.OpChooseLeafFirstN, crush.OpChooseLeafIndep, crush.OpChooseMSR:
		if st.Arg1, err = intField("num"); err != nil {
			return crush.Step{}, err
		}
		var tn string
		if err := json.Unmarshal(s["type"], &tn); err != nil {
			return crush.Step{}, fmt.Errorf("type: %w", err)
		}
		id, ok := typeIDs[tn]
		if !ok {
			return crush.Step{}, fmt.Errorf("unknown type %q", tn)
		}
		st.Arg2 = id
	case crush.OpSetChooseTries, crush.OpSetChooseLeafTries, crush.OpSetMSRDescents, crush.OpSetMSRCollisionTries:
		st.Arg1, err = intField("num")
	}
	return st, err
}
