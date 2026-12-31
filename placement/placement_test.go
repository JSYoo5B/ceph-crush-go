package placement

import (
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
)

// testMap is one straw2 host per OSD under a root, with a replicated rule
// over hosts (rule 0) and an indep rule over OSDs (rule 1).
func testMap(t testing.TB, osds int) *crush.Map {
	t.Helper()
	root := crush.Bucket{ID: -1, Type: 2, Algorithm: crush.Straw2}
	spec := crush.Spec{MaxDevices: int32(osds)}
	for i := range osds {
		host := crush.Bucket{ID: crush.ItemID(-2 - i), Type: 1, Algorithm: crush.Straw2,
			Items: []crush.ItemID{crush.ItemID(i)}, Weights: []uint32{0x10000}}
		spec.Buckets = append(spec.Buckets, host)
		root.Items = append(root.Items, host.ID)
		root.Weights = append(root.Weights, 0x10000)
	}
	spec.Buckets = append(spec.Buckets, root)
	spec.Rules = []crush.Rule{
		{ID: 0, Type: crush.Replicated, Steps: []crush.Step{
			{Op: crush.OpTake, Arg1: -1}, {Op: crush.OpChooseLeafFirstN, Arg1: 0, Arg2: 1}, {Op: crush.OpEmit}}},
		{ID: 1, Type: crush.Erasure, Steps: []crush.Step{
			{Op: crush.OpTake, Arg1: -1}, {Op: crush.OpChooseLeafIndep, Arg1: 0, Arg2: 1}, {Op: crush.OpEmit}}},
	}
	spec.Tunables = crush.Tunables{ChooseTotalTries: 50, ChooseLeafDescendOnce: 1, ChooseLeafVaryR: 1, ChooseLeafStable: 1, MSRDescents: 100, MSRCollisionTries: 100}
	m, err := crush.NewMap(spec)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func testSpec(t testing.TB) Spec {
	s := Spec{Epoch: 7, CRUSH: testMap(t, 6)}
	for range 6 {
		s.OSDs = append(s.OSDs, OSDState{Exists: true, Up: true, Weight: 0x10000, PrimaryAffinity: 0x10000})
	}
	s.Pools = []Pool{
		{ID: 1, Type: Replicated, Size: 3, Rule: 0, PGNum: 16, PGPNum: 16, ObjectHash: HashRJenkins, HashPSPool: true},
		{ID: 2, Type: Erasure, Size: 3, Rule: 1, PGNum: 8, PGPNum: 8, ObjectHash: HashRJenkins, HashPSPool: true,
			ECOptimizations: true, NonPrimaryShards: []Shard{1}},
	}
	return s
}

func TestNewClusterRefusals(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Spec)
		want   error
	}{
		{"no CRUSH map", func(s *Spec) { s.CRUSH = nil }, crush.ErrInvalidInput},
		{"negative pool", func(s *Spec) { s.Pools[0].ID = -1 }, crush.ErrInvalidInput},
		{"duplicate pool", func(s *Spec) { s.Pools[1].ID = 1 }, crush.ErrInvalidInput},
		{"pool type", func(s *Spec) { s.Pools[0].Type = 2 }, crush.ErrUnsupported},
		{"zero size", func(s *Spec) { s.Pools[0].Size = 0 }, crush.ErrInvalidInput},
		{"zero pg_num", func(s *Spec) { s.Pools[0].PGNum = 0 }, crush.ErrInvalidInput},
		{"huge pg_num", func(s *Spec) { s.Pools[0].PGNum = 1<<31 + 1 }, crush.ErrInvalidInput},
		{"zero pgp_num", func(s *Spec) { s.Pools[0].PGPNum = 0 }, crush.ErrInvalidInput},
		{"linux hash", func(s *Spec) { s.Pools[0].ObjectHash = 1 }, crush.ErrUnsupported},
		{"missing rule", func(s *Spec) { s.Pools[0].Rule = 9 }, crush.ErrInvalidInput},
		{"ec optimizations on replicated", func(s *Spec) { s.Pools[0].ECOptimizations = true }, crush.ErrInvalidInput},
		{"non-primary shards without ec optimizations", func(s *Spec) { s.Pools[1].ECOptimizations = false }, crush.ErrInvalidInput},
		{"shard out of range", func(s *Spec) { s.Pools[1].NonPrimaryShards = []Shard{3} }, crush.ErrInvalidInput},
		{"negative shard", func(s *Spec) { s.Pools[1].NonPrimaryShards = []Shard{NoShard} }, crush.ErrInvalidInput},
		{"repeated shard", func(s *Spec) { s.Pools[1].NonPrimaryShards = []Shard{1, 1} }, crush.ErrInvalidInput},
		{"override of a missing pool", func(s *Spec) { s.PGTemp = map[PG][]OSD{{Pool: 9}: {1}} }, crush.ErrInvalidInput},
		{"upmap of a missing pool", func(s *Spec) { s.PGUpmapItems = map[PG][]UpmapItem{{Pool: 9}: {{0, 1}}} }, crush.ErrInvalidInput},
		{"short optimized pg_temp", func(s *Spec) { s.PGTemp = map[PG][]OSD{{Pool: 2, Seed: 1}: {1, 2}} }, crush.ErrUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := testSpec(t)
			tc.change(&s)
			_, err := NewCluster(s)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			var ie *crush.InputError
			if !errors.As(err, &ie) || ie.Field == "" {
				t.Fatalf("error %v is not an *crush.InputError with a field", err)
			}
		})
	}
	// An override outside the pool's PG range is kept and never applies.
	s := testSpec(t)
	s.PGTemp = map[PG][]OSD{{Pool: 2, Seed: 99}: {1}}
	if _, err := NewCluster(s); err != nil {
		t.Fatalf("inert override refused: %v", err)
	}
}

func TestMapErrors(t *testing.T) {
	c, err := NewCluster(testSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Map(PG{Pool: 5}); !errors.Is(err, ErrNoPool) {
		t.Errorf("missing pool: %v", err)
	}
	if _, err := c.Map(PG{Pool: 1, Seed: 16}); !errors.Is(err, ErrPGOutOfRange) {
		t.Errorf("seed 16 of 16: %v", err)
	}
	if _, err := c.ObjectToPG(Locator{Pool: 5}, "x"); !errors.Is(err, ErrNoPool) {
		t.Errorf("object in a missing pool: %v", err)
	}
}

// On stock Tentacle, sample in two namespaces reduces to seed 6 with eight PGs.
// A locator key replaces the name before the namespace is included.
func TestObjectToPGWithHash(t *testing.T) {
	c, err := NewCluster(testSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		namespace, key, name string
		hash                 uint32
	}{
		{"", "", "sample", 0x782e0bc6},
		{"blue", "", "sample", 0xe8672dde},
		{"blue", "sample", "other", 0xe8672dde},
	} {
		loc := Locator{Pool: 2, Namespace: tc.namespace, Key: tc.key}
		pg, hash, err := c.ObjectToPGWithHash(loc, tc.name)
		if err != nil || pg != (PG{Pool: 2, Seed: 6}) || hash != tc.hash {
			t.Errorf("%+v: PG %v, hash %#x, error %v", tc, pg, hash, err)
		}
		if plain, err := c.ObjectToPG(loc, tc.name); err != nil || plain != pg {
			t.Errorf("ObjectToPG: %v, %v, want %v", plain, err, pg)
		}
	}
	pg, hash, err := c.ObjectToPGWithHash(Locator{Pool: 5}, "sample")
	if !errors.Is(err, ErrNoPool) || pg != (PG{}) || hash != 0 {
		t.Errorf("missing pool: %v, %#x, %v", pg, hash, err)
	}
}

func TestStableMod(t *testing.T) {
	for n := uint32(1); n <= 300; n++ {
		mask := seedMask(n)
		if mask < n-1 || mask>>1 >= n {
			t.Fatalf("mask %#x for %d", mask, n)
		}
		for x := range uint32(2048) {
			v := stableMod(x, n, mask)
			if v >= n {
				t.Fatalf("stableMod(%d, %d) = %d", x, n, v)
			}
			// Growing the count by one keeps every value except those
			// that move to the new seed.
			if w := stableMod(x, n+1, seedMask(n+1)); w != v && w != n {
				t.Fatalf("stableMod(%d) moved from %d to %d when %d grew", x, v, w, n)
			}
		}
	}
}

// TestShardOrder checks a k=2 m=1 pool with non-primary shard 1.
// The MON stores pg_temp in primary-first order [5,3,1] and reports
// the acting set in shard order [5,1,3].
func TestShardOrder(t *testing.T) {
	s := testSpec(t)
	s.PGTemp = map[PG][]OSD{{Pool: 2, Seed: 3}: {5, 3, 1}}
	c, err := NewCluster(s)
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.Map(PG{Pool: 2, Seed: 3})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.Acting, []OSD{5, 1, 3}) || m.ActingPrimary != 5 || m.PrimaryShard != 0 {
		t.Fatalf("acting %v primary %d shard %d", m.Acting, m.ActingPrimary, m.PrimaryShard)
	}
}

// TestPrimaryShard checks the shard search of a pool with ECOptimizations
// and a pg_temp entry (stored order, then the translation back to a shard),
// and the plain position search otherwise.
func TestPrimaryShard(t *testing.T) {
	s := testSpec(t)
	s.PGTemp = map[PG][]OSD{{Pool: 2, Seed: 3}: {5, 3, 1}}
	s.PrimaryTemp = map[PG]OSD{{Pool: 2, Seed: 3}: 3}
	c, err := NewCluster(s)
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.Map(PG{Pool: 2, Seed: 3})
	if err != nil {
		t.Fatal(err)
	}
	// Stored order [5 3 1]: osd.3 is at position 1, which the translation
	// maps to shard 2, where Acting [5 1 3] holds it.
	if m.ActingPrimary != 3 || m.PrimaryShard != 2 {
		t.Fatalf("primary %d shard %d, want 3 and 2", m.ActingPrimary, m.PrimaryShard)
	}
	for seed := range uint32(8) {
		m, err := c.Map(PG{Pool: 2, Seed: seed})
		if err != nil {
			t.Fatal(err)
		}
		if seed != 3 && m.ActingPrimary != NoOSD && (m.PrimaryShard < 0 || m.Acting[m.PrimaryShard] != m.ActingPrimary) {
			t.Errorf("PG 2.%x: shard %d does not hold primary %d in %v", seed, m.PrimaryShard, m.ActingPrimary, m.Acting)
		}
	}
	m, err = c.Map(PG{Pool: 1, Seed: 0})
	if err != nil {
		t.Fatal(err)
	}
	if m.PrimaryShard != NoShard {
		t.Fatalf("replicated PG shard %d", m.PrimaryShard)
	}
}

func TestUpmapOwnership(t *testing.T) {
	pg := PG{Pool: 1, Seed: 2}
	s := testSpec(t)
	c, err := NewCluster(s)
	if err != nil {
		t.Fatal(err)
	}
	base, err := c.Map(pg)
	if err != nil {
		t.Fatal(err)
	}
	first, second := base.Raw[0], base.Raw[1]
	s.PGUpmapPrimaries = map[PG]OSD{pg: second}
	for _, full := range []bool{false, true} {
		if full {
			s.PGUpmap = map[PG][]OSD{pg: slices.Clone(base.Raw)}
		}
		c, err := NewCluster(s)
		if err != nil {
			t.Fatal(err)
		}
		m, err := c.Map(pg)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(m.Raw, base.Raw) || m.Up[0] != second || m.Up[1] != first {
			t.Fatalf("full=%t: raw %v, up %v, original %v", full, m.Raw, m.Up, base.Raw)
		}
		m.Up[0] = NoOSD
		if m.Raw[0] != first || m.Acting[0] != second || (full && !slices.Equal(c.upmap[pg], base.Raw)) {
			t.Fatalf("full=%t: override or result mutation escaped its slice", full)
		}
	}
}

func TestResultsAreCopies(t *testing.T) {
	s := testSpec(t)
	s.PGTemp = map[PG][]OSD{{Pool: 1, Seed: 2}: {4, 1, 0}}
	c, err := NewCluster(s)
	if err != nil {
		t.Fatal(err)
	}
	s.PGTemp[PG{Pool: 1, Seed: 2}][0] = 3 // the caller's map is not shared
	a, _ := c.Map(PG{Pool: 1, Seed: 2})
	if a.Acting[0] != 4 {
		t.Fatalf("NewCluster shares the caller's pg_temp: %v", a.Acting)
	}
	a.Acting[0], a.Up[0], a.Raw[0] = 99, 99, 99
	b, _ := c.Map(PG{Pool: 1, Seed: 2})
	if b.Acting[0] == 99 || b.Up[0] == 99 || b.Raw[0] == 99 {
		t.Fatalf("results share memory: %+v", b)
	}
}

func TestConcurrentMap(t *testing.T) {
	c, err := NewCluster(testSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	want := map[PG]Mapping{}
	for seed := range uint32(16) {
		pg := PG{Pool: 1, Seed: seed}
		want[pg], _ = c.Map(pg)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for pg, w := range want {
				got, err := c.Map(pg)
				if err != nil || !slices.Equal(got.Acting, w.Acting) {
					t.Errorf("PG %v: %v %v", pg, got, err)
				}
			}
		})
	}
	wg.Wait()
}

// FuzzCluster builds bounded cluster values with arbitrary OSD states and
// overrides and checks that NewCluster refuses with a sentinel or returns a
// Cluster whose computations finish without panicking and keep the raw set
// within the pool size (a pg_upmap entry may set any length, as in the stock
// computation).
func FuzzCluster(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9})
	f.Add([]byte{0xff, 0, 0x80, 3, 3, 1, 0, 2, 5, 9, 1})
	m := testMap(f, 6)
	f.Fuzz(func(t *testing.T, data []byte) {
		next := func(limit int) int {
			if len(data) == 0 {
				return 0
			}
			v := int(data[0]) % limit
			data = data[1:]
			return v
		}
		s := Spec{CRUSH: m}
		for range 1 + next(8) {
			s.OSDs = append(s.OSDs, OSDState{Exists: next(4) != 0, Up: next(3) != 0,
				Weight: uint32(next(3)) << 15, PrimaryAffinity: uint32(next(5)) << 14})
		}
		for id := range 2 {
			p := Pool{ID: PoolID(id), Type: []PoolType{Replicated, Erasure}[next(2)], Size: uint8(next(5)),
				Rule: crush.RuleID(next(2)), PGNum: uint32(1 + next(20)), PGPNum: uint32(1 + next(20)),
				ObjectHash: HashRJenkins, HashPSPool: next(2) == 0}
			if p.Type == Erasure && next(2) == 0 {
				p.ECOptimizations = true
				p.NonPrimaryShards = []Shard{Shard(next(4))}
			}
			s.Pools = append(s.Pools, p)
		}
		osd := func() OSD { return OSD(next(10) - 1) }
		pg := func() PG { return PG{Pool: PoolID(next(2)), Seed: uint32(next(24))} }
		s.PGUpmap = map[PG][]OSD{pg(): {osd(), osd(), osd()}}
		s.PGUpmapItems = map[PG][]UpmapItem{pg(): {{osd(), osd()}, {osd(), osd()}}}
		s.PGUpmapPrimaries = map[PG]OSD{pg(): osd()}
		s.PGTemp = map[PG][]OSD{pg(): {osd(), osd(), osd()}}
		s.PrimaryTemp = map[PG]OSD{pg(): osd()}
		c, err := NewCluster(s)
		if err != nil {
			if !errors.Is(err, crush.ErrInvalidInput) && !errors.Is(err, crush.ErrUnsupported) {
				t.Fatalf("NewCluster error without sentinel: %v", err)
			}
			return
		}
		for _, p := range s.Pools {
			for seed := range p.PGNum {
				mp, err := c.Map(PG{Pool: p.ID, Seed: seed})
				if err != nil {
					if !errors.Is(err, crush.ErrUnsupported) {
						t.Fatalf("Map: %v", err)
					}
					continue
				}
				if len(mp.Raw) > int(p.Size) {
					t.Fatalf("PG %d.%d: sets larger than size %d: %+v", p.ID, seed, p.Size, mp)
				}
			}
		}
	})
}

// TestActingPGsMatchesMap checks that the scan, which skips the parts of a
// Mapping it does not report, selects the PGs whose acting set holds the OSD.
func TestActingPGsMatchesMap(t *testing.T) {
	s := testSpec(t)
	s.PGTemp = map[PG][]OSD{
		{Pool: 1, Seed: 2}: {4, 1, 0},
		{Pool: 2, Seed: 3}: {5, 3, 1},
		{Pool: 1, Seed: 5}: {99}, // no usable member: the up set applies
	}
	s.PrimaryTemp = map[PG]OSD{{Pool: 1, Seed: 1}: 0}
	s.OSDs[2].Up = false // leaves holes in the erasure pool
	c, err := NewCluster(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, osd := range []OSD{0, 1, 2, 3, 4, 5, 6, NoOSD} {
		var want []PG
		for _, p := range s.Pools {
			for seed := range p.PGNum {
				m, err := c.Map(PG{Pool: p.ID, Seed: seed})
				if err != nil {
					t.Fatal(err)
				}
				if slices.Contains(m.Acting, osd) {
					want = append(want, m.PG)
				}
			}
		}
		got, err := c.ActingPGs(osd)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("osd %d: got %v, %v, want %v", osd, got, err, want)
		}
		if (osd == 0 || osd == NoOSD) && len(got) == 0 {
			t.Errorf("osd %d: no PG matches, so the comparison covers nothing", osd)
		}
	}
}

// TestRefusedRule checks that a rule crush.Map.Execute refuses fails only the
// pool that uses it.
func TestRefusedRule(t *testing.T) {
	root := crush.Bucket{ID: -1, Type: 1, Algorithm: crush.Straw2, Items: []crush.ItemID{0, 1}, Weights: []uint32{0x10000, 0x10000}}
	steps := []crush.Step{{Op: crush.OpTake, Arg1: -1}, {Op: crush.OpChooseFirstN}, {Op: crush.OpEmit}}
	m, err := crush.NewMap(crush.Spec{
		MaxDevices: 2, Buckets: []crush.Bucket{root}, Tunables: crush.Tunables{ChooseTotalTries: 50},
		Rules: []crush.Rule{{ID: 0, Type: crush.Replicated, Steps: steps}, {ID: 1, Type: 9, Steps: steps}},
	})
	if err != nil {
		t.Fatal(err)
	}
	pool := func(id PoolID, rule crush.RuleID) Pool {
		return Pool{ID: id, Type: Replicated, Size: 2, Rule: rule, PGNum: 1, PGPNum: 1, ObjectHash: HashRJenkins}
	}
	osd := OSDState{Exists: true, Up: true, Weight: 0x10000, PrimaryAffinity: 0x10000}
	c, err := NewCluster(Spec{
		CRUSH: m, Pools: []Pool{pool(1, 0), pool(2, 1)}, OSDs: []OSDState{osd, osd},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.Map(PG{Pool: 1}); err != nil || len(got.Up) != 2 {
		t.Errorf("pool with a supported rule: %+v, %v", got, err)
	}
	if got, err := c.Map(PG{Pool: 2}); !errors.Is(err, crush.ErrUnsupported) || got.Up != nil {
		t.Errorf("pool with a refused rule: %+v, %v, want ErrUnsupported", got, err)
	}
}
