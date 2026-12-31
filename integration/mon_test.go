package integration

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/integration/convert"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// compareMON asks the MON for every PG and for objects in a namespace, and
// compares at the same epoch.
//
// compareMON reports false, comparing nothing, when some answer carries an
// epoch other than the compared one.
func (n *native) compareMON(t *testing.T, c *placement.Cluster, spec placement.Spec) bool {
	var pools []struct {
		ID   int64  `json:"poolnum"`
		Name string `json:"poolname"`
	}
	if err := json.Unmarshal(n.ceph("osd", "lspools", "--format", "json"), &pools); err != nil {
		t.Fatal(err)
	}
	client := n.clientTargets(t, c, spec)
	type objectQuery struct {
		pool            placement.PoolID
		namespace, name string
	}
	var queries []objectQuery
	var script strings.Builder
	for _, p := range spec.Pools {
		for seed := uint32(0); seed < p.PGNum; seed++ {
			fmt.Fprintf(&script, "echo PG; ceph pg map %s --format json; echo\n", pgName(p.ID, seed))
		}
	}
	for _, p := range pools {
		for i := range 8 {
			q := objectQuery{pool: placement.PoolID(p.ID), namespace: fmt.Sprintf("ns%d", i%3), name: fmt.Sprintf("obj-%d", i)}
			if i%3 == 0 {
				q.namespace = ""
			}
			queries = append(queries, q)
			fmt.Fprintf(&script, "echo OBJ; ceph osd map %s %s %s --format json; echo\n", p.Name, q.name, q.namespace)
		}
	}
	out := n.shell("set -e\n" + script.String())
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	for i := 1; i < len(lines); i += 2 {
		var e struct {
			Epoch uint32 `json:"epoch"`
		}
		if err := json.Unmarshal([]byte(lines[i]), &e); err != nil {
			t.Fatalf("MON answer %q: %v", lines[i], err)
		}
		if e.Epoch != c.Epoch() {
			t.Logf("MON answered at epoch %d, compared epoch %d: comparing again", e.Epoch, c.Epoch())
			return false
		}
	}
	seen := make(map[placement.PG]int)
	objects := 0
	for i := 0; i+1 < len(lines); i += 2 {
		kind, body := lines[i], []byte(lines[i+1])
		switch kind {
		case "PG":
			var v struct {
				Epoch  uint32  `json:"epoch"`
				PGID   string  `json:"pgid"`
				Up     []int32 `json:"up"`
				Acting []int32 `json:"acting"`
			}
			if err := json.Unmarshal(body, &v); err != nil {
				t.Fatalf("pg map %s: %v", body, err)
			}
			if v.Epoch != c.Epoch() {
				t.Fatalf("MON answered at epoch %d, compared epoch %d", v.Epoch, c.Epoch())
			}
			pg, err := convert.PGID(v.PGID)
			if err != nil {
				t.Fatal(err)
			}
			m, err := c.Map(pg)
			if err != nil || !slices.Equal(m.Up, toOSDs(v.Up)) || !slices.Equal(m.Acting, toOSDs(v.Acting)) {
				t.Errorf("pg map %s: got up %v acting %v (err %v), want up %v acting %v", v.PGID, m.Up, m.Acting, err, v.Up, v.Acting)
			}
			seen[pg]++
		case "OBJ":
			var v struct {
				Epoch         uint32  `json:"epoch"`
				PoolID        int64   `json:"pool_id"`
				ObjName       string  `json:"objname"`
				PGID          string  `json:"pgid"`
				Up            []int32 `json:"up"`
				UpPrimary     int64   `json:"up_primary"`
				Acting        []int32 `json:"acting"`
				ActingPrimary int64   `json:"acting_primary"`
			}
			if err := json.Unmarshal(body, &v); err != nil {
				t.Fatalf("osd map %s: %v", body, err)
			}
			if v.Epoch != c.Epoch() {
				t.Fatalf("MON answered at epoch %d, compared epoch %d", v.Epoch, c.Epoch())
			}
			q := queries[objects]
			full := q.name
			if q.namespace != "" {
				full = q.namespace + "/" + q.name
			}
			if placement.PoolID(v.PoolID) != q.pool || v.ObjName != full {
				t.Fatalf("osd map answer %s does not match the query %+v", body, q)
			}
			want, err := convert.PGID(v.PGID)
			if err != nil {
				t.Fatal(err)
			}
			got, err := c.ObjectToPG(placement.Locator{Pool: q.pool, Namespace: q.namespace}, q.name)
			if err != nil || got != want {
				t.Errorf("osd map %s: PG %v (err %v), want %v", full, got, err, want)
				objects++
				continue
			}
			m, err := c.Map(got)
			if err != nil || !slices.Equal(m.Up, toOSDs(v.Up)) || m.UpPrimary != primary(v.UpPrimary) ||
				!slices.Equal(m.Acting, toOSDs(v.Acting)) || m.ActingPrimary != primary(v.ActingPrimary) {
				t.Errorf("osd map %s: got %+v (err %v), want %s", full, m, err, body)
			}
			objects++
		default:
			t.Fatalf("unexpected MON output %q", kind)
		}
	}
	compareClient(t, c, client)
	if err := checkPGCoverage(spec.Pools, seen); err != nil {
		t.Fatalf("MON epoch %d: %v", c.Epoch(), err)
	}
	t.Logf("MON: %d PGs and %d objects compared", len(seen), objects)
	if objects != len(queries) {
		t.Fatalf("compared %d of %d objects with the MON", objects, len(queries))
	}
	return true
}

func toOSDs(in []int32) []placement.OSD {
	out := make([]placement.OSD, len(in))
	for i, o := range in {
		out[i] = placement.OSD(o)
	}
	return out
}
