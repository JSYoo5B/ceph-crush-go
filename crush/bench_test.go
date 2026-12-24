package crush_test

import (
	"fmt"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/internal/bucketdata"
)

// benchShape is a root of racks of hosts of devices, all straw2.
type benchShape struct {
	name                 string
	racks, hosts, device int // children per parent
}

// small resembles a lab cluster of 32 devices. large has 4000 devices in
// 200 hosts, with 20 items in each host and rack.
var benchShapes = []benchShape{
	{"small", 2, 4, 4},
	{"large", 10, 20, 20},
}

// Rule IDs of benchSpec.
const (
	benchFirstN crush.RuleID = iota
	benchIndep
	benchMSRFirstN
	benchMSRIndep
)

// benchSpec builds the hierarchy with device weights of 1.0 to 1.75, so
// siblings differ. Every rule spreads its result over hosts.
func benchSpec(s benchShape) crush.Spec {
	const hostType, rackType, rootType = 1, 2, 3
	root := crush.Bucket{ID: -1, Type: rootType, Algorithm: crush.Straw2}
	spec := crush.Spec{Tunables: jewel}
	nextID := crush.ItemID(-2)
	bucket := func(typ uint16) crush.Bucket {
		b := crush.Bucket{ID: nextID, Type: typ, Algorithm: crush.Straw2}
		nextID--
		return b
	}
	add := func(b *crush.Bucket, item crush.ItemID, weight uint32) {
		b.Items = append(b.Items, item)
		b.Weights = append(b.Weights, weight)
	}
	total := func(b crush.Bucket) (sum uint32) {
		for _, w := range b.Weights {
			sum += w
		}
		return sum
	}
	for range s.racks {
		rack := bucket(rackType)
		for range s.hosts {
			host := bucket(hostType)
			for range s.device {
				add(&host, crush.ItemID(spec.MaxDevices), 0x10000+uint32(spec.MaxDevices%4)*0x4000)
				spec.MaxDevices++
			}
			spec.Buckets = append(spec.Buckets, host)
			add(&rack, host.ID, total(host))
		}
		spec.Buckets = append(spec.Buckets, rack)
		add(&root, rack.ID, total(rack))
	}
	spec.Buckets = append(spec.Buckets, root)

	take := crush.Step{Op: crush.OpTake, Arg1: -1}
	emit := crush.Step{Op: crush.OpEmit}
	msr := []crush.Step{take, {Op: crush.OpChooseMSR, Arg1: 3, Arg2: hostType}, {Op: crush.OpChooseMSR, Arg1: 2}, emit}
	spec.Rules = []crush.Rule{
		{ID: benchFirstN, Type: crush.Replicated, Steps: []crush.Step{take, {Op: crush.OpChooseLeafFirstN, Arg2: hostType}, emit}},
		{ID: benchIndep, Type: crush.Erasure, Steps: []crush.Step{take, {Op: crush.OpChooseLeafIndep, Arg2: hostType}, emit}},
		{ID: benchMSRFirstN, Type: crush.MSRFirstN, Steps: msr},
		{ID: benchMSRIndep, Type: crush.MSRIndep, Steps: msr},
	}
	return spec
}

// withChooseArgs adds a set at index 0 that replaces the IDs of every
// bucket and gives it three positional weight sets.
func withChooseArgs(spec crush.Spec) crush.Spec {
	set := crush.ChooseArgSet{Index: 0}
	for _, b := range spec.Buckets {
		arg := crush.ChooseArg{Bucket: b.ID, IDs: b.Items}
		for position := range uint32(3) {
			weights := make([]uint32, len(b.Weights))
			for i, w := range b.Weights {
				weights[i] = w - w/16*position
			}
			arg.WeightSets = append(arg.WeightSets, weights)
		}
		set.Buckets = append(set.Buckets, arg)
	}
	spec.ChooseArgs = []crush.ChooseArgSet{set}
	return spec
}

func benchMap(b *testing.B, spec crush.Spec) *crush.Map {
	b.Helper()
	m, err := crush.NewMap(spec)
	if err != nil {
		b.Fatal(err)
	}
	return m
}

// deviceWeights returns in-weights of 1.0. With reweighted, one device in
// 16 is out and another is half in, which adds rejected attempts.
func deviceWeights(n int32, reweighted bool) []uint32 {
	w := make([]uint32, n)
	for i := range w {
		w[i] = 0x10000
		if reweighted {
			switch i % 16 {
			case 3:
				w[i] = 0
			case 11:
				w[i] = 0x8000
			}
		}
	}
	return w
}

// runExecute runs rule over successive inputs, so the result averages
// over placements instead of repeating one descent.
func runExecute(b *testing.B, m *crush.Map, rule crush.RuleID, size int, weights []uint32) {
	b.Helper()
	b.ReportAllocs()
	x := uint32(0)
	for b.Loop() {
		if _, err := m.Execute(rule, x, size, weights, 0); err != nil {
			b.Fatal(err)
		}
		x++
	}
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "mappings/s")
}

func BenchmarkNewMap(b *testing.B) {
	for _, shape := range benchShapes {
		plain := benchSpec(shape)
		for _, v := range []struct {
			name string
			spec crush.Spec
		}{{"plain", plain}, {"choose_args", withChooseArgs(plain)}} {
			b.Run(shape.name+"/"+v.name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := crush.NewMap(v.spec); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func BenchmarkHash2(b *testing.B) {
	b.ReportAllocs()
	h := uint32(0)
	for b.Loop() {
		h = crush.Hash2(h, 7)
	}
}

// BenchmarkBucket chooses three devices directly from one bucket, which
// isolates the draw of each algorithm. 64 items is the most a tree holds.
func BenchmarkBucket(b *testing.B) {
	for _, alg := range []struct {
		name string
		alg  crush.Algorithm
	}{{"uniform", crush.Uniform}, {"list", crush.List}, {"tree", crush.Tree}, {"straw", crush.Straw}, {"straw2", crush.Straw2}} {
		for _, items := range []int{8, 64} {
			b.Run(fmt.Sprintf("%s/%d", alg.name, items), func(b *testing.B) {
				bucket := crush.Bucket{ID: -1, Type: 1, Algorithm: alg.alg}
				for i := range items {
					weight := uint32(0x10000)
					if alg.alg != crush.Uniform {
						weight += uint32(i%4) * 0x4000
					}
					bucket.Items = append(bucket.Items, crush.ItemID(i))
					bucket.Weights = append(bucket.Weights, weight)
				}
				var err error
				switch alg.alg {
				case crush.List:
					bucket.ListSums, err = bucketdata.ListSums(bucket.Weights)
				case crush.Tree:
					bucket.TreeNodeWeights, err = bucketdata.TreeNodeWeights(bucket.Weights)
				case crush.Straw:
					bucket.StrawValues, err = bucketdata.StrawValues(bucket.Weights, 1)
				}
				if err != nil {
					b.Fatal(err)
				}
				m := benchMap(b, crush.Spec{
					MaxDevices: int32(items),
					Buckets:    []crush.Bucket{bucket},
					Rules: []crush.Rule{{Type: crush.Replicated, Steps: []crush.Step{
						{Op: crush.OpTake, Arg1: -1}, {Op: crush.OpChooseFirstN}, {Op: crush.OpEmit}}}},
					Tunables: jewel,
				})
				runExecute(b, m, 0, 3, deviceWeights(int32(items), false))
			})
		}
	}
}

// BenchmarkExecute chooses three hosts for firstn and six positions for the
// other rules.
func BenchmarkExecute(b *testing.B) {
	for _, shape := range benchShapes {
		spec := benchSpec(shape)
		plain := benchMap(b, spec)
		args := benchMap(b, withChooseArgs(spec))
		in, reweighted := deviceWeights(spec.MaxDevices, false), deviceWeights(spec.MaxDevices, true)
		for _, rule := range []struct {
			name string
			id   crush.RuleID
			size int
		}{{"firstn", benchFirstN, 3}, {"indep", benchIndep, 6}, {"msr_firstn", benchMSRFirstN, 6}, {"msr_indep", benchMSRIndep, 6}} {
			for _, v := range []struct {
				name    string
				m       *crush.Map
				weights []uint32
			}{{"plain", plain, in}, {"choose_args", args, in}, {"reweighted", plain, reweighted}} {
				b.Run(shape.name+"/"+rule.name+"/"+v.name, func(b *testing.B) {
					runExecute(b, v.m, rule.id, rule.size, v.weights)
				})
			}
		}
	}
}

// BenchmarkExecuteParallel shares one map between GOMAXPROCS goroutines.
func BenchmarkExecuteParallel(b *testing.B) {
	spec := benchSpec(benchShapes[1])
	m := benchMap(b, spec)
	weights := deviceWeights(spec.MaxDevices, false)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for x := uint32(0); pb.Next(); x++ {
			if _, err := m.Execute(benchFirstN, x, 3, weights, 0); err != nil {
				b.Error(err)
				return
			}
		}
	})
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "mappings/s")
}
