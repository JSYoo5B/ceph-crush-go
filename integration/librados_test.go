package integration

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/integration/convert"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// clientTarget is the stock librados client's own placement of one object,
// read from the Objecter's _calc_target log lines for an operation on it.
type clientTarget struct {
	loc     placement.Locator
	name    string
	pg      placement.PG
	acting  []placement.OSD
	primary placement.OSD
	shard   placement.Shard
}

var (
	clientTargetLine = regexp.MustCompile(`_calc_target target (\S+) @(\d+)(?:;([^:\s]+))?(?::(\S+))? -> pgid (\d+\.[0-9a-f]+)`)
	clientActualLine = regexp.MustCompile(`_calc_target\s+raw pgid (\d+\.[0-9a-f]+) -> actual (\d+\.[0-9a-f]+)(?:s(\d+))? acting \[([^\]]*)\] primary (-?\d+)`)
)

// clientScript stats the objects of a JSON query list from the python rados
// binding with debug_objecter 20 logged to stderr. The operations time out
// after two seconds when the OSDs are frozen; only their targets are used.
const clientScript = `
import json, sys, rados
qs = json.load(sys.stdin)
c = rados.Rados(conffile='/etc/ceph/ceph.conf', conf={
    'debug_objecter': '20/20', 'log_to_stderr': 'true', 'err_to_stderr': 'true',
    'log_file': '', 'rados_osd_op_timeout': '2'})
c.connect()
ops = []
for q in qs:
    io = c.open_ioctx2(q['pool'])
    io.set_namespace(q['namespace'])
    io.set_locator_key(q['key'])
    ops.append(io.aio_stat(q['name'], lambda *a: None))
for op in ops:
    op.wait_for_complete()
c.shutdown()
`

// clientTargets submits a stat of eight objects per pool, most with an
// object locator key and some in a namespace, and of one object with a
// locator key in every PG, from a stock librados client
// (the python rados binding of the pinned image), and reads the PG, acting
// set and acting primary that the client's Objecter computed for each from
// its log. The client fetches the newest map when it connects, so a caller
// that sees the same epoch before and after this call knows the client used
// that epoch.
func (n *native) clientTargets(t *testing.T, c *placement.Cluster, spec placement.Spec) []clientTarget {
	t.Helper()
	type query struct {
		Pool      int64  `json:"pool"`
		Namespace string `json:"namespace"`
		Key       string `json:"key"`
		Name      string `json:"name"`
	}
	var qs []query
	for _, p := range spec.Pools {
		for i := range 8 {
			q := query{Pool: int64(p.ID), Name: fmt.Sprintf("lk-%d-%d", p.ID, i)}
			if i%4 != 3 {
				q.Key = fmt.Sprintf("key-%d", i%5)
			}
			if i%3 == 1 {
				q.Namespace = "ns1"
			}
			qs = append(qs, q)
		}
		// One object with a locator key in every PG of the pool. The key is
		// chosen with ObjectToPG; a wrong choice only leaves a PG uncovered,
		// the client's own result is what is compared.
		for seed := uint32(0); seed < p.PGNum; seed++ {
			for k := 0; ; k++ {
				key := fmt.Sprintf("pk-%d-%d", seed, k)
				pg, err := c.ObjectToPG(placement.Locator{Pool: p.ID, Key: key, Namespace: "ns2"}, "x")
				if err != nil {
					t.Fatal(err)
				}
				if pg.Seed == seed {
					qs = append(qs, query{Pool: int64(p.ID), Namespace: "ns2", Key: key, Name: fmt.Sprintf("pg-%d-%d", p.ID, seed)})
					break
				}
			}
		}
	}
	js, err := json.Marshal(qs)
	if err != nil {
		t.Fatal(err)
	}
	out := n.shell("cat > /tmp/client.py <<'PY'\n" + clientScript + "PY\n" +
		"cat > /tmp/client.json <<'JS'\n" + string(js) + "\nJS\n" +
		"python3 /tmp/client.py < /tmp/client.json 2>&1\n")
	type target struct {
		loc  placement.Locator
		name string
	}
	pending := map[string]target{}
	var got []clientTarget
	for _, line := range strings.Split(string(out), "\n") {
		if m := clientTargetLine.FindStringSubmatch(line); m != nil {
			pool, err := strconv.ParseInt(m[2], 10, 64)
			if err != nil {
				t.Fatalf("client log %q: %v", line, err)
			}
			pending[m[5]] = target{loc: placement.Locator{Pool: placement.PoolID(pool), Namespace: m[3], Key: m[4]}, name: m[1]}
			continue
		}
		m := clientActualLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		tg, ok := pending[m[1]]
		if !ok {
			t.Fatalf("client log %q has no target line", line)
		}
		delete(pending, m[1])
		pg, err := convert.PGID(m[2])
		if err != nil {
			t.Fatal(err)
		}
		var acting []placement.OSD
		for _, f := range strings.Split(m[4], ",") {
			if f = strings.TrimSpace(f); f == "" {
				continue
			}
			v, err := strconv.ParseInt(f, 10, 32)
			if err != nil {
				t.Fatalf("client log %q: %v", line, err)
			}
			acting = append(acting, placement.OSD(v))
		}
		pr, err := strconv.ParseInt(m[5], 10, 64)
		if err != nil {
			t.Fatalf("client log %q: %v", line, err)
		}
		shard := placement.NoShard
		if m[3] != "" {
			v, err := strconv.ParseInt(m[3], 10, 8)
			if err != nil {
				t.Fatalf("client log %q: %v", line, err)
			}
			shard = placement.Shard(v)
		}
		got = append(got, clientTarget{loc: tg.loc, name: tg.name, pg: pg, acting: acting, primary: primary(pr), shard: shard})
	}
	if len(got) != len(qs) {
		t.Fatalf("client log has targets for %d of %d objects:\n%s", len(got), len(qs), out)
	}
	for i, q := range qs {
		g := got[i]
		if g.name != q.Name || int64(g.loc.Pool) != q.Pool || g.loc.Namespace != q.Namespace || g.loc.Key != q.Key {
			t.Fatalf("client target %d is %+v, want %+v", i, g, q)
		}
	}
	return got
}

// compareClient compares the PG, acting set, acting primary and primary
// shard of every client target with Cluster.ObjectToPG and Cluster.Map.
func compareClient(t *testing.T, c *placement.Cluster, targets []clientTarget) {
	t.Helper()
	keys, shards := 0, 0
	for _, g := range targets {
		pg, err := c.ObjectToPG(g.loc, g.name)
		if err != nil || pg != g.pg {
			t.Errorf("client %+v %s: PG %v (err %v), want %v", g.loc, g.name, pg, err, g.pg)
			continue
		}
		m, err := c.Map(pg)
		if err != nil || !slices.Equal(m.Acting, g.acting) || m.ActingPrimary != g.primary || m.PrimaryShard != g.shard {
			t.Errorf("client %+v %s: acting %v primary %d shard %d (err %v), want %v primary %d shard %d",
				g.loc, g.name, m.Acting, m.ActingPrimary, m.PrimaryShard, err, g.acting, g.primary, g.shard)
		}
		if g.shard != placement.NoShard {
			shards++
		}
		if g.loc.Key != "" {
			keys++
		}
	}
	t.Logf("client: %d objects compared, %d with a locator key, %d with a primary shard", len(targets), keys, shards)
}
