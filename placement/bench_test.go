package placement_test

import (
	"fmt"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// benchSize is a two-level straw2 map and the PG count of each of its
// three pools.
type benchSize struct {
	name           string
	hosts, perHost int
	pgs            uint32
}

// small has 32 OSDs and 384 PGs. large has 4000 OSDs and 12288 PGs.
var benchSizes = []benchSize{
	{"small", 8, 4, 128},
	{"large", 200, 20, 4096},
}

// Pool IDs of benchSpec: size 3 replicated, 4+2 EC and 4+2 EC with
// ec_optimizations.
const (
	benchReplicated placement.PoolID = 1 + iota
	benchErasure
	benchOptimized
)

// benchSpec builds a healthy cluster. With overrides, one PG in 16 has a
// full upmap, one in four has an upmap item and one in 32 has temporary
// sets, and one OSD in eight has reduced primary affinity.
func benchSpec(b *testing.B, size benchSize, overrides bool) placement.Spec {
	b.Helper()
	osds := size.hosts * size.perHost
	root := crush.Bucket{ID: -1, Type: 2, Algorithm: crush.Straw2}
	cs := crush.Spec{MaxDevices: int32(osds), Tunables: crush.Tunables{
		ChooseTotalTries: 50, ChooseLeafDescendOnce: 1, ChooseLeafVaryR: 1, ChooseLeafStable: 1, StrawCalcVersion: 1,
		MSRDescents: 100, MSRCollisionTries: 100}}
	for h := range size.hosts {
		host := crush.Bucket{ID: crush.ItemID(-2 - h), Type: 1, Algorithm: crush.Straw2}
		for i := range size.perHost {
			host.Items = append(host.Items, crush.ItemID(h*size.perHost+i))
			host.Weights = append(host.Weights, 0x10000)
		}
		cs.Buckets = append(cs.Buckets, host)
		root.Items = append(root.Items, host.ID)
		root.Weights = append(root.Weights, uint32(size.perHost)*0x10000)
	}
	cs.Buckets = append(cs.Buckets, root)
	take, emit := crush.Step{Op: crush.OpTake, Arg1: -1}, crush.Step{Op: crush.OpEmit}
	cs.Rules = []crush.Rule{
		{ID: 0, Type: crush.Replicated, Steps: []crush.Step{take, {Op: crush.OpChooseLeafFirstN, Arg2: 1}, emit}},
		{ID: 1, Type: crush.Erasure, Steps: []crush.Step{take, {Op: crush.OpChooseLeafIndep, Arg2: 1}, emit}},
	}
	m, err := crush.NewMap(cs)
	if err != nil {
		b.Fatal(err)
	}

	pool := placement.Pool{PGNum: size.pgs, PGPNum: size.pgs, ObjectHash: placement.HashRJenkins, HashPSPool: true}
	replicated, erasure := pool, pool
	replicated.ID, replicated.Type, replicated.Size = benchReplicated, placement.Replicated, 3
	erasure.ID, erasure.Type, erasure.Size, erasure.Rule = benchErasure, placement.Erasure, 6, 1
	optimized := erasure
	optimized.ID, optimized.ECOptimizations, optimized.NonPrimaryShards = benchOptimized, true, []placement.Shard{1, 2, 3}
	s := placement.Spec{Epoch: 1, CRUSH: m, Pools: []placement.Pool{replicated, erasure, optimized}}
	for i := range osds {
		o := placement.OSDState{Exists: true, Up: true, Weight: 0x10000, PrimaryAffinity: 0x10000}
		if overrides && i%8 == 0 {
			o.PrimaryAffinity = 0x8000
		}
		s.OSDs = append(s.OSDs, o)
	}
	if !overrides {
		return s
	}
	s.PGUpmap = map[placement.PG][]placement.OSD{}
	s.PGUpmapItems = map[placement.PG][]placement.UpmapItem{}
	s.PGTemp = map[placement.PG][]placement.OSD{}
	s.PrimaryTemp = map[placement.PG]placement.OSD{}
	plain, err := placement.NewCluster(s)
	if err != nil {
		b.Fatal(err)
	}
	for _, p := range s.Pools {
		for seed := range p.PGNum {
			pg := placement.PG{Pool: p.ID, Seed: seed}
			// One OSD from each of Size consecutive hosts.
			set := make([]placement.OSD, p.Size)
			for i := range set {
				set[i] = placement.OSD((int(seed) + i) % size.hosts * size.perHost)
			}
			if seed%16 == 1 {
				s.PGUpmap[pg] = set
			}
			if seed%4 == 2 {
				mapping, err := plain.Map(pg)
				if err != nil {
					b.Fatal(err)
				}
				from := mapping.Up[0]
				// A neighbour in the same host keeps the failure domain.
				to := from - from%placement.OSD(size.perHost) + (from+1)%placement.OSD(size.perHost)
				s.PGUpmapItems[pg] = []placement.UpmapItem{{From: from, To: to}}
			}
			if seed%32 == 3 {
				s.PGTemp[pg] = set
				s.PrimaryTemp[pg] = set[0]
			}
		}
	}
	return s
}

// eachCluster runs f for every size, with and without overrides.
func eachCluster(b *testing.B, f func(*testing.B, *placement.Cluster, benchSize)) {
	for _, size := range benchSizes {
		for _, overrides := range []bool{false, true} {
			c, err := placement.NewCluster(benchSpec(b, size, overrides))
			if err != nil {
				b.Fatal(err)
			}
			b.Run(size.name+"/"+variant(overrides), func(b *testing.B) { f(b, c, size) })
		}
	}
}

func variant(overrides bool) string {
	if overrides {
		return "overrides"
	}
	return "plain"
}

func reportRate(b *testing.B, perOp float64, unit string) {
	b.ReportMetric(perOp*float64(b.N)/b.Elapsed().Seconds(), unit)
}

// BenchmarkNewCluster excludes the CRUSH map, which clusters share.
func BenchmarkNewCluster(b *testing.B) {
	for _, size := range benchSizes {
		for _, overrides := range []bool{false, true} {
			spec := benchSpec(b, size, overrides)
			b.Run(size.name+"/"+variant(overrides), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := placement.NewCluster(spec); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// BenchmarkObjectToPG uses names of the length RBD data objects have.
func BenchmarkObjectToPG(b *testing.B) {
	c, err := placement.NewCluster(benchSpec(b, benchSizes[0], false))
	if err != nil {
		b.Fatal(err)
	}
	var names [256]string
	for i := range names {
		names[i] = fmt.Sprintf("rbd_data.10226b8b4567.%016x", i)
	}
	for _, namespace := range []string{"", "images"} {
		name := "default"
		if namespace != "" {
			name = "namespace"
		}
		b.Run(name, func(b *testing.B) {
			loc := placement.Locator{Pool: benchReplicated, Namespace: namespace}
			b.ReportAllocs()
			b.SetBytes(int64(len(names[0]) + len(namespace)))
			i := 0
			for b.Loop() {
				if _, err := c.ObjectToPG(loc, names[i%len(names)]); err != nil {
					b.Fatal(err)
				}
				i++
			}
		})
	}
}

// BenchmarkMap visits the PGs of one pool in seed order.
func BenchmarkMap(b *testing.B) {
	eachCluster(b, func(b *testing.B, c *placement.Cluster, size benchSize) {
		for _, pool := range []struct {
			name string
			id   placement.PoolID
		}{{"replicated", benchReplicated}, {"erasure", benchErasure}, {"optimized", benchOptimized}} {
			b.Run(pool.name, func(b *testing.B) {
				b.ReportAllocs()
				i := uint32(0)
				for b.Loop() {
					if _, err := c.Map(placement.PG{Pool: pool.id, Seed: i % size.pgs}); err != nil {
						b.Fatal(err)
					}
					i++
				}
				reportRate(b, 1, "mappings/s")
			})
		}
	})
}

// BenchmarkActingPGs scans every PG of the three pools.
func BenchmarkActingPGs(b *testing.B) {
	eachCluster(b, func(b *testing.B, c *placement.Cluster, size benchSize) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := c.ActingPGs(0); err != nil {
				b.Fatal(err)
			}
		}
		reportRate(b, 3*float64(size.pgs), "pgs/s")
	})
}

// BenchmarkLookupParallel resolves objects to OSDs through one cluster from
// GOMAXPROCS goroutines.
func BenchmarkLookupParallel(b *testing.B) {
	eachCluster(b, func(b *testing.B, c *placement.Cluster, _ benchSize) {
		var names [256]string
		for i := range names {
			names[i] = fmt.Sprintf("rbd_data.10226b8b4567.%016x", i)
		}
		loc := placement.Locator{Pool: benchReplicated}
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for i := 0; pb.Next(); i++ {
				pg, err := c.ObjectToPG(loc, names[i%len(names)])
				if err == nil {
					_, err = c.Map(pg)
				}
				if err != nil {
					b.Error(err)
					return
				}
			}
		})
		reportRate(b, 1, "lookups/s")
	})
}
