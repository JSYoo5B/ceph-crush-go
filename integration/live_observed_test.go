package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/integration/convert"
	"github.com/JSYoo5B/ceph-crush-go/placement"
	"github.com/JSYoo5B/ceph-testcontainers-go/ceph"
	"github.com/JSYoo5B/ceph-testcontainers-go/fault"
)

// TestLiveObserved leaves OSDs running through recovery and PG splits.
// A primary may still report an earlier epoch after the MON advances.
// Compare each report with its own map once the PGs have settled.
func TestLiveObserved(t *testing.T) {
	nativeEnabled(t)
	ctx := context.Background()
	n := nativeCluster(t, ctx, liveLayout)
	n.maps = map[uint32]*placement.Cluster{}

	n.ceph("osd", "set-require-min-compat-client", "squid", "--yes-i-really-mean-it")
	var pools []*ceph.Pool
	for _, cfg := range []ceph.PoolConfig{
		{Name: "rep", PGNum: 32, Replicas: 3, FailureDomain: "host"},
		{Name: "rack", PGNum: 8, Replicas: 2, FailureDomain: "rack"},
		{Name: "ssd", PGNum: 16, Replicas: 2, FailureDomain: "host", DeviceClass: "ssd"},
		{Name: "legacy", PGNum: 8, Replicas: 3, FailureDomain: "host", NoHashPSPool: true},
		{Name: "ec", PGNum: 16, FailureDomain: "host", ErasureCode: &ceph.ErasureCodeConfig{K: 2, M: 1}},
	} {
		p, err := n.c.CreatePool(ctx, cfg)
		if err != nil {
			t.Fatalf("create pool %s: %v", cfg.Name, err)
		}
		pools = append(pools, p)
	}
	n.ceph("osd", "erasure-code-profile", "set", "msr42", "k=4", "m=2",
		"crush-failure-domain=host", "crush-num-failure-domains=3", "crush-osds-per-failure-domain=2")
	n.ceph("osd", "crush", "rule", "create-erasure", "msr42", "msr42")
	cli := [][]string{{"msr", "8", "8", "erasure", "msr42", "msr42"}}
	if n.release.ECOptimizations {
		n.ceph("osd", "erasure-code-profile", "set", "ec21opt", "k=2", "m=1", "crush-failure-domain=host")
		cli = append(cli, []string{"ecopt", "8", "8", "erasure", "ec21opt"})
	}
	for _, p := range cli {
		n.ceph(append([]string{"osd", "pool", "create"}, p...)...)
		n.ceph("osd", "pool", "set", p[0], "pg_autoscale_mode", "off")
		if p[0] == "ecopt" {
			n.ceph("osd", "pool", "set", "ecopt", "allow_ec_optimizations", "true")
		}
		h, err := n.c.Pool(ctx, p[0])
		if err != nil {
			t.Fatalf("pool %s: %v", p[0], err)
		}
		pools = append(pools, h)
	}
	for _, p := range pools {
		n.ceph("osd", "pool", "set", p.Name, "pg_autoscale_mode", "off")
	}
	n.shell(`for p in ` + poolNames(pools) + `; do
  for i in $(seq 0 63); do echo "object $i of $p" | rados -p "$p" put "data-$i" -; done
done`)
	n.compareObserved("initial", pools)

	osds, err := n.c.OSDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var osd5 *ceph.OSDContainer
	for _, o := range osds {
		if o.ID == 5 {
			osd5 = o
		}
	}
	if osd5 == nil {
		t.Fatal("no osd.5")
	}
	lease, err := fault.Pause(ctx, n.c, osd5)
	t.Cleanup(func() { _ = lease.Resume(context.Background()) })
	if err != nil {
		t.Fatalf("freeze osd.5: %v", err)
	}
	n.osdUpIs(5, false)
	n.compareObserved("osd.5 frozen and marked down by its peers", pools)
	if err := lease.Resume(ctx); err != nil {
		t.Fatalf("resume osd.5: %v", err)
	}
	n.osdUpIs(5, true)
	n.compareObserved("osd.5 resumed", pools)

	n.ceph("osd", "out", "2")
	n.compareObserved("osd.2 out, data backfilled", pools)

	rep := n.poolID("rep")
	n.ceph("osd", "primary-affinity", "osd.1", "0.3")
	n.ceph("osd", "reweight", "3", "0.6")
	n.ceph("osd", "pg-upmap-items", pgName(rep, 0), "0", "5")
	n.ceph("osd", "pg-upmap", pgName(rep, 1), "0", "3", "4")
	n.upmapPrimary(rep, 3)
	n.compareObserved("affinity, reweight and upmap", pools)

	n.ceph("osd", "pool", "set", "rep", "pg_num", "48")
	n.ceph("osd", "pool", "set", "ec", "pg_num", "24")
	n.compareObserved("pg_num raised and split by the OSDs", pools)

	n.ceph("osd", "in", "2")
	n.compareObserved("osd.2 in again", pools)
}

func poolNames(pools []*ceph.Pool) string {
	names := make([]string, len(pools))
	for i, p := range pools {
		names[i] = p.Name
	}
	return strings.Join(names, " ")
}

// osdUpIs polls the MON until the OSD's up state is up, for at most three
// minutes.
func (n *native) osdUpIs(id int, up bool) {
	t := n.t
	t.Helper()
	for range 90 {
		var d struct {
			OSDs []struct {
				OSD int `json:"osd"`
				Up  int `json:"up"`
			} `json:"osds"`
		}
		if err := json.Unmarshal(n.ceph("osd", "dump", "--format", "json"), &d); err != nil {
			t.Fatal(err)
		}
		for _, o := range d.OSDs {
			if o.OSD == id && (o.Up != 0) == up {
				return
			}
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("osd.%d did not become up=%v", id, up)
}

// currentEpoch returns the MON's current OSDMap epoch.
func (n *native) currentEpoch() uint32 {
	var v struct {
		Epoch uint32 `json:"epoch"`
	}
	if err := json.Unmarshal(n.ceph("osd", "stat", "--format", "json"), &v); err != nil {
		n.t.Fatal(err)
	}
	return v.Epoch
}

// clusterAt returns the Cluster of an OSDMap epoch from the stock maps of
// that epoch, and caches the result.
func (n *native) clusterAt(epoch uint32) *placement.Cluster {
	t := n.t
	t.Helper()
	if c, ok := n.maps[epoch]; ok {
		return c
	}
	sec := splitSections(n.shell(fmt.Sprintf(`ceph osd getmap %d -o /tmp/obs.bin >/dev/null 2>&1
osdmaptool /tmp/obs.bin --export-crush /tmp/obs-crush.bin >/dev/null 2>&1
echo '@@crush'; crushtool -i /tmp/obs-crush.bin --dump
echo; echo '@@bin'; base64 -w0 /tmp/obs-crush.bin
echo; echo '@@osdbin'; base64 -w0 /tmp/obs.bin
echo; echo '@@osd'; osdmaptool /tmp/obs.bin --dump json 2>/dev/null
`, epoch)))
	spec, err := placementInput(sec, false)
	if err != nil {
		t.Fatalf("epoch %d: %v", epoch, err)
	}
	if spec.Epoch != epoch {
		t.Fatalf("getmap %d returned epoch %d", epoch, spec.Epoch)
	}
	c, err := placement.NewCluster(spec)
	if err != nil {
		t.Fatalf("epoch %d: NewCluster: %v", epoch, err)
	}
	n.maps[epoch] = c
	return c
}

// observedPG is one PG report with the computation it is compared to.
type observedPG struct {
	pool  string
	state ceph.PGState
	pg    placement.PG
}

// snapshotPGs reads Pool.PGs of every pool. It reports whether the
// snapshot is settled: no PG is peering, unknown or creating, every PG of
// the current pg_num is reported, and no report predates a change of its
// PG's placement in the current map.
func (n *native) snapshotPGs(pools []*ceph.Pool) ([]observedPG, uint32, string) {
	t := n.t
	t.Helper()
	cur := n.currentEpoch()
	now := n.clusterAt(cur)
	var all []observedPG
	for _, p := range pools {
		snap, err := p.PGs(context.Background())
		if err != nil {
			return nil, cur, fmt.Sprintf("pool %s: %v", p.Name, err)
		}
		id := n.poolID(p.Name)
		pgNum := uint32(0)
		for seed := uint32(0); ; seed++ {
			if _, err := now.Map(placement.PG{Pool: id, Seed: seed}); err != nil {
				pgNum = seed
				break
			}
		}
		if len(snap.PGs) != int(pgNum) {
			return nil, cur, fmt.Sprintf("pool %s: %d PGs reported, pg_num %d", p.Name, len(snap.PGs), pgNum)
		}
		for _, s := range snap.PGs {
			pg, err := convert.PGID(string(s.PGID))
			if err != nil {
				t.Fatalf("pool %s: %v", p.Name, err)
			}
			for _, w := range []string{"peering", "unknown", "creating", "activating"} {
				if strings.Contains(s.State, w) {
					return nil, cur, fmt.Sprintf("PG %s is %s", s.PGID, s.State)
				}
			}
			if s.ReportedEpoch == 0 {
				return nil, cur, fmt.Sprintf("PG %s has no report", s.PGID)
			}
			if s.ReportedEpoch < cur {
				then, err1 := n.clusterAt(s.ReportedEpoch).Map(pg)
				later, err2 := now.Map(pg)
				if err1 != nil || err2 != nil || !samePlacement(then, later) {
					return nil, cur, fmt.Sprintf("PG %s reported at epoch %d, moved by epoch %d", s.PGID, s.ReportedEpoch, cur)
				}
			}
			all = append(all, observedPG{pool: p.Name, state: s, pg: pg})
		}
	}
	return all, cur, ""
}

// samePlacement checks the sets and primaries that running OSDs report.
// A PG can keep this placement across epochs even when the raw set changes.
func samePlacement(a, b placement.Mapping) bool {
	return slices.Equal(a.Up, b.Up) && a.UpPrimary == b.UpPrimary &&
		slices.Equal(a.Acting, b.Acting) && a.ActingPrimary == b.ActingPrimary
}

func osdsOf(in []int) []placement.OSD {
	out := make([]placement.OSD, len(in))
	for i, v := range in {
		out[i] = placement.OSD(v)
	}
	return out
}

// compareObserved compares the PG reports, object placements and CRUSH
// hierarchy of the running cluster once the PG reports settle, for at most
// six minutes.
func (n *native) compareObserved(label string, pools []*ceph.Pool) {
	t := n.t
	t.Helper()
	var pgs []observedPG
	var cur uint32
	var why string
	for try := 0; ; try++ {
		pgs, cur, why = n.snapshotPGs(pools)
		if why == "" {
			break
		}
		if try == 120 {
			t.Fatalf("%s: PG reports did not settle: %s", label, why)
		}
		time.Sleep(3 * time.Second)
	}
	t.Run(label, func(t *testing.T) {
		epochs := map[uint32]int{}
		temp := 0
		for _, o := range pgs {
			c := n.clusterAt(o.state.ReportedEpoch)
			m, err := c.Map(o.pg)
			want := placement.Mapping{
				Up: osdsOf(o.state.Up), UpPrimary: placement.OSD(o.state.UpPrimary),
				Acting: osdsOf(o.state.Acting), ActingPrimary: placement.OSD(o.state.ActingPrimary),
			}
			if err != nil || !samePlacement(m, want) {
				t.Errorf("PG %s (%s, reported at epoch %d): up %v/%d acting %v/%d (err %v), reported up %v/%d acting %v/%d",
					o.state.PGID, o.state.State, o.state.ReportedEpoch, m.Up, m.UpPrimary, m.Acting, m.ActingPrimary, err,
					want.Up, want.UpPrimary, want.Acting, want.ActingPrimary)
			}
			epochs[o.state.ReportedEpoch]++
			if !slices.Equal(m.Up, m.Acting) {
				temp++
			}
		}
		t.Logf("%d PG reports compared at %d epochs (current %d), %d with acting differing from up", len(pgs), len(epochs), cur, temp)
		n.compareObjectPlacements(t, pools)
		n.compareHierarchy(t)
	})
}

// compareObjectPlacements compares Pool.ObjectPlacement for written and
// unwritten objects in two namespaces of every pool.
func (n *native) compareObjectPlacements(t *testing.T, pools []*ceph.Pool) {
	count := 0
	for _, p := range pools {
		for i := range 8 {
			ns := ""
			if i%2 == 1 {
				ns = "ns1"
			}
			name := "data-" + strconv.Itoa(i)
			op, err := p.ObjectPlacement(context.Background(), ns, name)
			if err != nil {
				t.Fatalf("pool %s object %s: %v", p.Name, name, err)
			}
			c := n.clusterAt(op.OSDMapEpoch)
			pg, err := c.ObjectToPG(placement.Locator{Pool: placement.PoolID(op.PoolID), Namespace: ns}, name)
			if err != nil {
				t.Fatal(err)
			}
			m, err := c.Map(pg)
			wantPG, perr := convert.PGID(string(op.PGID))
			if perr != nil {
				t.Fatal(perr)
			}
			want := placement.Mapping{
				Up: osdsOf(op.Up), UpPrimary: placement.OSD(op.UpPrimary),
				Acting: osdsOf(op.Acting), ActingPrimary: placement.OSD(op.ActingPrimary),
			}
			if err != nil || pg != wantPG || !samePlacement(m, want) {
				t.Errorf("pool %s object %q/%s at epoch %d: PG %v up %v acting %v (err %v), MON PG %v up %v acting %v",
					p.Name, ns, name, op.OSDMapEpoch, pg, m.Up, m.Acting, err, wantPG, want.Up, want.Acting)
			}
			count++
		}
	}
	t.Logf("%d object placements compared", count)
}

// compareHierarchy compares Observer.CRUSHHierarchy with the converted maps
// of its epoch: every bucket's children and edge weights, every device's
// reweight and every pool's rule.
func (n *native) compareHierarchy(t *testing.T) {
	obs, err := ceph.Observe(n.c)
	if err != nil {
		t.Fatal(err)
	}
	var h ceph.CRUSHHierarchy
	for try := 0; ; try++ {
		h, err = obs.CRUSHHierarchy(context.Background())
		if err == nil {
			break
		}
		if !errors.Is(err, ceph.ErrSampleChanged) || try == 10 {
			t.Fatalf("CRUSH hierarchy: %v", err)
		}
	}
	sec := splitSections(n.shell(fmt.Sprintf(`ceph osd getmap %d -o /tmp/obs.bin >/dev/null 2>&1
osdmaptool /tmp/obs.bin --export-crush /tmp/obs-crush.bin >/dev/null 2>&1
echo '@@crush'; crushtool -i /tmp/obs-crush.bin --dump
echo; echo '@@osd'; osdmaptool /tmp/obs.bin --dump json 2>/dev/null
`, h.Epoch)))
	cm, err := convert.CRUSH(sec["crush"])
	if err != nil {
		t.Fatal(err)
	}
	buckets := map[crush.ItemID]crush.Bucket{}
	for _, b := range cm.Spec.Buckets {
		buckets[b.ID] = b
	}
	if len(h.Buckets) != len(buckets) {
		t.Errorf("hierarchy has %d buckets, the map %d", len(h.Buckets), len(buckets))
	}
	for _, hb := range h.Buckets {
		b, ok := buckets[crush.ItemID(hb.ID)]
		if !ok {
			t.Errorf("hierarchy bucket %d (%s) not in the map", hb.ID, hb.Name)
			continue
		}
		got := map[crush.ItemID]uint32{}
		for _, c := range hb.Children {
			w, err := convert.Fixed(c.Weight)
			if err != nil {
				t.Fatalf("bucket %s child %d: %v", hb.Name, c.ID, err)
			}
			got[crush.ItemID(c.ID)] = w
		}
		want := map[crush.ItemID]uint32{}
		for i, it := range b.Items {
			want[it] = b.Weights[i]
		}
		if len(got) != len(want) {
			t.Errorf("bucket %s: children %v, map %v", hb.Name, got, want)
			continue
		}
		for id, w := range want {
			if gw, ok := got[id]; !ok || gw != w {
				t.Errorf("bucket %s: children %v, map %v", hb.Name, got, want)
				break
			}
		}
	}
	m, err := crush.NewMap(cm.Spec)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := convert.OSDMap(sec["osd"], m)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range h.Devices {
		w, err := convert.Fixed(d.Reweight)
		if err != nil {
			t.Fatalf("osd.%d reweight: %v", d.ID, err)
		}
		if d.ID < 0 || d.ID >= len(spec.OSDs) || spec.OSDs[d.ID].Weight != w {
			t.Errorf("osd.%d: hierarchy reweight %v, map %+v", d.ID, d.Reweight, spec.OSDs)
		}
	}
	rules := map[placement.PoolID]crush.RuleID{}
	for _, p := range spec.Pools {
		rules[p.ID] = p.Rule
	}
	for _, p := range h.Pools {
		if r, ok := rules[placement.PoolID(p.ID)]; !ok || int(r) != p.RuleID {
			t.Errorf("pool %s: hierarchy rule %d, map %d", p.Name, p.RuleID, r)
		}
	}
	t.Logf("CRUSH hierarchy at epoch %d: %d buckets, %d devices, %d pools compared", h.Epoch, len(h.Buckets), len(h.Devices), len(h.Pools))
}
