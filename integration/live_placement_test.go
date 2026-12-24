package integration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/osdmap"
	"github.com/JSYoo5B/ceph-crush-go/placement"
	"github.com/JSYoo5B/ceph-testcontainers-go/fault"
)

// livePools are the pools of TestLivePlacement: name, then the arguments of
// ceph osd pool create after the name.
var livePools = [][]string{
	{"rep", "32", "32", "replicated", "rep-host"},
	{"rack", "8", "8", "replicated", "rep-rack"},
	{"ssd", "16", "12", "replicated", "rep-ssd"},
	{"legacy", "8", "8", "replicated", "rep-host"},
	{"ec", "16", "16", "erasure", "ec21", "ec21"},
	{"ecopt", "8", "8", "erasure", "ec21", "ec21"},
	{"ecmap", "8", "8", "erasure", "ec21map", "ec21"},
	{"msr", "8", "8", "erasure", "msr42", "msr42"},
	{"loc", "12", "12", "replicated", "rep-host"},
}

// TestLivePlacement freezes the OSDs so peering cannot clear temporary
// overrides. After each MON change, compare the exported map with
// osdmaptool, then check the MON and librados at the same epoch.
// Only the offline mark-out case lacks a corresponding MON epoch.
//
// Set CEPH_CRUSH_CAPTURE to an existing directory to inspect tool output
// when diagnosing a mismatch.
func TestLivePlacement(t *testing.T) {
	nativeEnabled(t)
	ctx := context.Background()
	n := nativeCluster(t, ctx, liveLayout)

	n.ceph("config", "set", "mon", "mon_osd_report_timeout", "3600")
	n.ceph("osd", "set-require-min-compat-client", "squid", "--yes-i-really-mean-it")
	n.ceph("osd", "crush", "rule", "create-replicated", "rep-host", "default", "host")
	n.ceph("osd", "crush", "rule", "create-replicated", "rep-rack", "default", "rack")
	n.ceph("osd", "crush", "rule", "create-replicated", "rep-ssd", "default", "host", "ssd")
	n.ceph("osd", "erasure-code-profile", "set", "ec21", "k=2", "m=1", "crush-failure-domain=host")
	n.ceph("osd", "erasure-code-profile", "set", "msr42", "k=4", "m=2",
		"crush-failure-domain=host", "crush-num-failure-domains=3", "crush-osds-per-failure-domain=2")
	n.ceph("osd", "crush", "rule", "create-erasure", "ec21", "ec21")
	n.ceph("osd", "crush", "rule", "create-erasure", "msr42", "msr42")
	// allow_ec_optimizations is new in Tentacle.
	ecopt := n.release != "squid"
	if ecopt {
		// Data chunks on shards 1 and 2 make shard 2 the non-primary one. Squid
		// refuses this profile.
		n.ceph("osd", "erasure-code-profile", "set", "ec21map", "k=2", "m=1", "mapping=_DD", "crush-failure-domain=host")
	}
	for _, p := range livePools {
		if (p[0] == "ecopt" || p[0] == "ecmap") && !ecopt {
			continue
		}
		n.ceph(append([]string{"osd", "pool", "create"}, p...)...)
		n.ceph("osd", "pool", "set", p[0], "pg_autoscale_mode", "off")
	}
	n.ceph("osd", "pool", "set", "rack", "size", "2")
	n.ceph("osd", "pool", "set", "ssd", "size", "2")
	n.ceph("osd", "pool", "set", "legacy", "hashpspool", "false", "--yes-i-really-mean-it")
	if ecopt {
		n.ceph("osd", "pool", "set", "ecopt", "allow_ec_optimizations", "true")
		n.ceph("osd", "pool", "set", "ecmap", "allow_ec_optimizations", "true")
	}

	osds, err := n.c.OSDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range osds {
		lease, err := fault.Pause(ctx, n.c, o)
		t.Cleanup(func() { _ = lease.Resume(context.Background()) })
		if err != nil {
			t.Fatalf("freeze osd.%d: %v", o.ID, err)
		}
	}
	n.comparePlacement("initial")

	n.ceph("osd", "out", "2")
	n.ceph("osd", "reweight", "3", "0.6")
	n.ceph("osd", "primary-affinity", "osd.1", "0.3")
	n.ceph("osd", "primary-affinity", "osd.4", "0")
	n.comparePlacement("out, reweight, primary affinity")

	n.ceph("osd", "crush", "weight-set", "create", "rep", "positional")
	n.ceph("osd", "crush", "weight-set", "reweight", "rep", "osd.0", "0.2", "0.5", "0.9")
	n.ceph("osd", "crush", "weight-set", "reweight", "rep", "h1", "1.5", "0.4", "2")
	n.comparePlacement("pool weight set")

	rep := n.poolID("rep")
	n.ceph("osd", "pg-upmap-items", pgName(rep, 0), "0", "5", "1", "4")
	n.ceph("osd", "pg-upmap", pgName(rep, 1), "0", "2", "4")
	n.ceph("osd", "pg-upmap", pgName(rep, 2), "2", "0", "4") // osd.2 is out: the entry is ignored
	n.ceph("osd", "pg-upmap-items", pgName(rep, 2), "0", "5")
	n.upmapPrimary(rep, 3)
	n.upmapPrimary(n.poolID("rack"), 1)
	n.comparePlacement("upmap")
	// osd.5 marked out in memory: the pg_upmap_items entries aimed at it are
	// skipped, the other items of the same PG still apply.
	n.compareOffline("upmap, osd.5 out offline", 5)

	n.ceph("osd", "pg-temp", pgName(rep, 5), "4", "1", "0")
	n.ceph("osd", "pg-temp", pgName(rep, 6), "2", "5")
	n.ceph("osd", "primary-temp", pgName(rep, 7), "1")
	n.ceph("osd", "pg-temp", pgName(n.poolID("ec"), 2), "5", "3", "1")
	if ecopt {
		for _, name := range []string{"ecopt", "ecmap"} {
			id := n.poolID(name)
			n.ceph("osd", "pg-temp", pgName(id, 0), "5", "3", "1")
			n.ceph("osd", "pg-temp", pgName(id, 1), "1", "4", "5")
			n.ceph("osd", "primary-temp", pgName(id, 1), "4")
		}
	}
	n.comparePlacement("pg_temp, primary_temp")

	n.ceph("osd", "set", "noup")
	n.ceph("osd", "down", "5")
	n.comparePlacement("down")

	n.ceph("osd", "pool", "set", "rack", "pgp_num", "6")
	n.ceph("osd", "pool", "set", "ssd", "pg_num", "20")
	n.comparePlacement("pg_num and pgp_num")

	n.ceph("osd", "in", "2")
	n.ceph("osd", "rm-pg-upmap-items", pgName(rep, 0))
	n.comparePlacement("in again")

	n.affinityAtBoundary(rep, 32)
	n.comparePlacement("primary affinity at the hash boundary")

	// osd.5 is down (noup is set) and stays in the CRUSH map.
	n.ceph("osd", "rm", "5")
	n.comparePlacement("osd removed from the map, kept in CRUSH")
}

// affinityAtBoundary sets the primary affinity of the up primary of a PG of
// pool (whose pgp_num, a power of two, is pgp) to exactly the value the
// affinity draw of that OSD takes for the PG, the case where the comparison
// of draw and affinity decides between keeping and skipping the OSD. It
// picks a PG whose first up OSD has the default affinity and a draw above
// zero.
func (n *native) affinityAtBoundary(pool placement.PoolID, pgp uint32) {
	t := n.t
	t.Helper()
	for seed := uint32(0); seed < pgp; seed++ {
		var v struct {
			Up []int32 `json:"up"`
		}
		if err := json.Unmarshal(n.ceph("pg", "map", pgName(pool, seed), "--format", "json"), &v); err != nil {
			t.Fatal(err)
		}
		if len(v.Up) == 0 || v.Up[0] == 1 || v.Up[0] == 4 {
			continue // osd.1 and osd.4 already have an affinity
		}
		pps := crush.Hash2(seed&(pgp-1), uint32(pool))
		draw := crush.Hash2(pps, uint32(v.Up[0])) >> 16
		if draw == 0 {
			continue
		}
		w := strconv.FormatFloat(float64(draw)/65536, 'g', -1, 64)
		t.Logf("primary affinity of osd.%d set to %s (draw %#x of PG %s)", v.Up[0], w, draw, pgName(pool, seed))
		n.ceph("osd", "primary-affinity", fmt.Sprintf("osd.%d", v.Up[0]), w)
		return
	}
	t.Fatal("no PG for the primary affinity boundary")
}

// comparePlacement compares one epoch with osdmaptool and the MON.
// The MON may move to a new epoch while it is asked (the MGR raises pg_num
// in steps, for example). An attempt whose MON answers carry another epoch
// compares nothing with the MON and starts again from a new export; value
// differences are never retried.
func (n *native) comparePlacement(label string) {
	n.t.Helper()
	for attempt := range 8 {
		if n.comparePlacementOnce(label, attempt, "") {
			return
		}
		time.Sleep(10 * time.Second)
	}
	n.t.Fatalf("%s: the MON epoch did not hold still for one comparison", label)
}

// compareOffline compares the map of the current epoch after osdmaptool
// marks osd out in memory (--mark-out, which osdmaptool never saves), with
// osdmaptool only: the MON never serves that map. It reaches map states the
// MON does not keep, such as a pg_upmap_items entry aimed at an out OSD.
func (n *native) compareOffline(label string, osd int) {
	n.t.Helper()
	n.comparePlacementOnce(label, 0, fmt.Sprintf("--mark-out %d", osd))
}

// comparePlacementOnce reports whether the MON stayed at the exported
// epoch. A non-empty mark supplies offline osdmaptool arguments and
// skips the MON comparison.
func (n *native) comparePlacementOnce(label string, attempt int, mark string) bool {
	t := n.t
	t.Helper()
	out := n.shell(`M="` + mark + `"
ceph osd getmap -o /tmp/osdmap.bin >/dev/null 2>&1
osdmaptool /tmp/osdmap.bin --export-crush /tmp/crush.bin >/dev/null 2>&1
echo '@@crush'; crushtool -i /tmp/crush.bin --dump
echo; echo '@@bin'; base64 -w0 /tmp/crush.bin
echo; echo '@@osdbin'; base64 -w0 /tmp/osdmap.bin
echo; echo '@@osd'; osdmaptool /tmp/osdmap.bin $M --dump json 2>/dev/null | grep -v '^marking OSD'
echo; echo '@@pgs'; osdmaptool /tmp/osdmap.bin $M --test-map-pgs-dump-all 2>/dev/null | grep -v '^marking OSD'
echo; echo '@@objects'
for p in $(osdmaptool /tmp/osdmap.bin --dump json 2>/dev/null | python3 -c 'import json,sys; print(" ".join(str(p["pool"]) for p in json.load(sys.stdin)["pools"]))'); do
  for i in $(seq 0 31); do osdmaptool /tmp/osdmap.bin $M --test-map-object obj-$i --pool $p 2>/dev/null | grep "^ object" | sed "s/^/$p /"; done
done
`)
	if dir := os.Getenv("CEPH_CRUSH_CAPTURE"); dir != "" {
		name := filepath.Join(dir, fmt.Sprintf("%s-%d.txt", strings.NewReplacer(" ", "_", ",", "").Replace(label), attempt))
		if err := os.WriteFile(name, out, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sections := splitSections(out)
	spec, err := placementInput(sections, mark != "")
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	c, err := placement.NewCluster(spec)
	if err != nil {
		t.Fatalf("%s: NewCluster: %v", label, err)
	}
	t.Logf("%s: epoch %d, %d pools, %d upmap, %d upmap items, %d upmap primaries, %d pg_temp, %d primary_temp",
		label, spec.Epoch, len(spec.Pools), len(spec.PGUpmap), len(spec.PGUpmapItems), len(spec.PGUpmapPrimaries), len(spec.PGTemp), len(spec.PrimaryTemp))

	t.Run(fmt.Sprintf("%s/osdmaptool/%d", label, attempt), func(t *testing.T) {
		comparePGDump(t, c, sections["pgs"])
		compareObjects(t, c, sections["objects"])
	})
	if mark != "" {
		return true
	}
	t.Run(fmt.Sprintf("%s/decoded/%d", label, attempt), func(t *testing.T) {
		compareDecoded(t, sections)
	})
	held := false
	t.Run(fmt.Sprintf("%s/mon/%d", label, attempt), func(t *testing.T) {
		held = n.compareMON(t, c, spec)
	})
	return held
}

// compareDecoded decodes the exported map and compares it with its stock dump
// and placement.
func compareDecoded(t *testing.T, sections map[string][]byte) {
	t.Helper()
	bin, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sections["osdbin"])))
	if err != nil {
		t.Fatal(err)
	}
	id, err := osdmap.Inspect(bin)
	if err != nil {
		t.Fatal(err)
	}
	s, err := osdmap.Decode(bin, id)
	if err != nil {
		t.Fatal(err)
	}
	var dump stockDump
	if err := json.Unmarshal(sections["osd"], &dump); err != nil {
		t.Fatal(err)
	}
	compareDump(t, id.Epoch, s, dump)
	comparePGDump(t, s.Placement(), sections["pgs"])
	for _, id := range s.PoolIDs() {
		if p, _ := s.Pool(id); p.DataShards.Stored {
			t.Logf("pool %s: %d data and %d coding shards, mapping %v", p.Name, p.DataShards.N, p.CodingShards.N, p.ShardMapping)
		}
	}
}
