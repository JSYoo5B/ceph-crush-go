package crush_test

import (
	"errors"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/internal/bucketdata"
)

// fuzzReader hands out bounded values from fuzz input; it returns zeros once
// the input is exhausted.
type fuzzReader struct{ b []byte }

func (r *fuzzReader) byte() byte {
	if len(r.b) == 0 {
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v
}

func (r *fuzzReader) n(limit int) int { return int(r.byte()) % limit }

// FuzzMap builds a bounded map from the fuzz input, with arbitrary
// algorithms, weights, algorithm data, tunables, rule steps and choose_args,
// and checks that NewMap either refuses it with a sentinel error or returns
// a Map whose executions terminate without panicking and stay within the
// result size.
func FuzzMap(f *testing.F) {
	f.Add([]byte{3, 2, 5, 5, 1, 0, 6, 0, 1, 4, 9, 9, 9})
	f.Add([]byte{6, 3, 1, 2, 3, 4, 5, 16, 16, 4, 0, 200, 17, 33, 1})
	f.Add([]byte{2, 4, 3, 3, 3, 7, 2, 2, 1, 0, 0, 0, 255, 255, 128, 1, 2})
	f.Add([]byte{2, 4, 3, 3, 3, 7, 2, 2, 1, 9, 9, 1, 255, 255, 128, 1, 2})
	f.Fuzz(func(t *testing.T, data []byte) {
		r := &fuzzReader{b: data}
		devices := 1 + r.n(12)
		spec := crush.Spec{MaxDevices: int32(devices)}
		spec.Tunables = crush.Tunables{
			ChooseLocalTries:         uint32(r.n(4)),
			ChooseLocalFallbackTries: uint32(r.n(6)),
			ChooseTotalTries:         uint32(r.n(60)),
			ChooseLeafDescendOnce:    uint32(r.n(2)),
			ChooseLeafVaryR:          uint8(r.n(5)),
			ChooseLeafStable:         uint8(r.n(2)),
			StrawCalcVersion:         uint8(r.n(2)),
			MSRDescents:              uint32(r.n(20)),
			MSRCollisionTries:        uint32(r.n(20)),
		}
		nb := 1 + r.n(5)
		for i := 0; i < nb; i++ {
			b := crush.Bucket{
				ID:        crush.ItemID(-1 - i),
				Type:      uint16(1 + r.n(3)),
				Algorithm: crush.Algorithm(1 + r.n(6)),
			}
			size := r.n(6)
			for j := 0; j < size; j++ {
				var item crush.ItemID
				if r.n(3) == 0 && i+1 < nb {
					item = crush.ItemID(-2 - i - r.n(nb-i-1)) // a later bucket: no cycles
				} else {
					item = crush.ItemID(r.n(devices + 1))
				}
				b.Items = append(b.Items, item)
				b.Weights = append(b.Weights, uint32(r.byte())<<uint(r.n(20)))
			}
			var err error
			switch b.Algorithm {
			case crush.Uniform:
				for j := range b.Weights {
					b.Weights[j] = b.Weights[0]
				}
			case crush.List:
				b.ListSums, err = bucketdata.ListSums(b.Weights)
			case crush.Tree:
				b.TreeNodeWeights, err = bucketdata.TreeNodeWeights(b.Weights)
				if r.n(4) == 0 && len(b.TreeNodeWeights) > 1 {
					b.TreeNodeWeights[r.n(len(b.TreeNodeWeights))] = uint32(r.byte())
				}
			case crush.Straw:
				b.StrawValues, err = bucketdata.StrawValues(b.Weights, spec.Tunables.StrawCalcVersion)
			}
			if err != nil && !errors.Is(err, crush.ErrInvalidInput) && !errors.Is(err, crush.ErrUnsupported) {
				t.Fatalf("helper error without sentinel: %v", err)
			}
			spec.Buckets = append(spec.Buckets, b)
		}
		ops := []crush.Op{
			crush.OpTake, crush.OpChooseFirstN, crush.OpChooseIndep, crush.OpChooseLeafFirstN,
			crush.OpChooseLeafIndep, crush.OpEmit, crush.OpSetChooseTries, crush.OpSetChooseLeafTries,
			crush.OpSetChooseLocalTries, crush.OpSetChooseLocalFallbackTries, crush.OpSetChooseLeafVaryR,
			crush.OpSetChooseLeafStable, crush.OpChooseMSR, crush.OpSetMSRDescents, crush.OpSetMSRCollisionTries,
		}
		for id := 0; id < 2; id++ {
			rule := crush.Rule{ID: crush.RuleID(id), Type: []crush.RuleType{crush.Replicated, crush.Erasure, crush.MSRFirstN, crush.MSRIndep}[r.n(4)]}
			rule.Steps = append(rule.Steps, crush.Step{Op: crush.OpTake, Arg1: int32(-1 - r.n(nb+1))})
			for s := r.n(6); s > 0; s-- {
				rule.Steps = append(rule.Steps, crush.Step{Op: ops[r.n(len(ops))], Arg1: int32(r.n(9)) - 2, Arg2: int32(r.n(4))})
			}
			rule.Steps = append(rule.Steps, crush.Step{Op: crush.OpEmit})
			spec.Rules = append(spec.Rules, rule)
		}
		if r.n(2) == 0 {
			b := spec.Buckets[r.n(nb)]
			arg := crush.ChooseArg{Bucket: b.ID}
			for p := r.n(3); p > 0; p-- {
				ws := make([]uint32, len(b.Items))
				for j := range ws {
					ws[j] = uint32(r.byte()) << 12
				}
				arg.WeightSets = append(arg.WeightSets, ws)
			}
			spec.ChooseArgs = []crush.ChooseArgSet{{Index: int64(r.n(2)), Buckets: []crush.ChooseArg{arg}}}
		}
		m, err := crush.NewMap(spec)
		if err != nil {
			if !errors.Is(err, crush.ErrInvalidInput) && !errors.Is(err, crush.ErrUnsupported) {
				t.Fatalf("NewMap error without sentinel: %v", err)
			}
			return
		}
		weights := make([]uint32, devices)
		for i := range weights {
			weights[i] = uint32(r.byte()) << 9
		}
		for id := 0; id < 2; id++ {
			for x := uint32(0); x < 8; x++ {
				numRep := r.n(8)
				got, err := m.Execute(crush.RuleID(id), x*7919+uint32(r.byte()), numRep, weights, int64(r.n(2)))
				if err != nil {
					if !errors.Is(err, crush.ErrUnsupported) {
						t.Fatalf("Execute error without ErrUnsupported: %v", err)
					}
					continue
				}
				if len(got) > numRep {
					t.Fatalf("rule %d: %d results for num_rep %d", id, len(got), numRep)
				}
			}
		}
	})
}
