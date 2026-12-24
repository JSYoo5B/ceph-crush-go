package integration

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/integration/convert"
)

// TestLiveCRUSH compares every rule on MON-built maps with crushtool.
// Each run covers x from 0 through 1023 with two weight vectors.
// Per-pool weight sets need the pool context supplied by TestLivePlacement.
func TestLiveCRUSH(t *testing.T) {
	nativeEnabled(t)
	ctx := context.Background()
	n := nativeCluster(t, ctx, liveLayout)

	n.compareCRUSH("initial")

	n.ceph("osd", "crush", "rule", "create-replicated", "rep-host", "default", "host")
	n.ceph("osd", "crush", "rule", "create-replicated", "rep-rack", "default", "rack")
	n.ceph("osd", "crush", "rule", "create-replicated", "rep-ssd", "default", "host", "ssd")
	n.ceph("osd", "crush", "rule", "create-replicated", "rep-hdd-osd", "default", "osd", "hdd")
	n.ceph("osd", "erasure-code-profile", "set", "ec21", "k=2", "m=1", "crush-failure-domain=host")
	n.ceph("osd", "crush", "rule", "create-erasure", "ec21", "ec21")
	n.ceph("osd", "set-require-min-compat-client", "squid", "--yes-i-really-mean-it")
	n.ceph("osd", "erasure-code-profile", "set", "msr42", "k=4", "m=2",
		"crush-failure-domain=host", "crush-num-failure-domains=3", "crush-osds-per-failure-domain=2")
	n.ceph("osd", "crush", "rule", "create-erasure", "msr42", "msr42")
	n.compareCRUSH("rules")

	n.ceph("osd", "crush", "reweight", "osd.1", "0.7")
	n.ceph("osd", "crush", "reweight", "osd.4", "1.234567")
	n.ceph("osd", "crush", "reweight", "osd.5", "0")
	n.compareCRUSH("reweight")

	n.ceph("osd", "crush", "weight-set", "create-compat")
	n.ceph("osd", "crush", "weight-set", "reweight-compat", "osd.2", "0.3")
	n.ceph("osd", "crush", "weight-set", "reweight-compat", "osd.3", "1.75")
	n.compareCRUSH("compat weight set")
	n.ceph("osd", "crush", "weight-set", "rm-compat")

	for _, profile := range []string{"legacy", "argonaut", "bobtail", "firefly", "hammer", "jewel", "optimal"} {
		n.ceph("osd", "crush", "tunables", profile)
		n.compareCRUSH("tunables " + profile)
	}

	// With the legacy profile straw2 is not an allowed algorithm, so a
	// bucket the MON adds is a straw bucket.
	n.ceph("osd", "crush", "tunables", "legacy")
	n.ceph("osd", "crush", "add-bucket", "h3", "host")
	n.ceph("osd", "crush", "move", "h3", "root=default", "rack=r1")
	n.ceph("osd", "crush", "move", "osd.5", "host=h3")
	n.ceph("osd", "crush", "reweight", "osd.5", "0.5")
	n.ceph("osd", "crush", "move", "osd.4", "host=h3")
	n.ceph("osd", "crush", "move", "osd.3", "host=h3")
	n.ceph("osd", "crush", "reweight", "osd.4", "1")
	n.ceph("osd", "crush", "reweight", "osd.3", "1")
	n.compareCRUSH("straw bucket, legacy")
	// Switching straw_calc_version does not recompute stored straw values:
	// h3 (weights 0.5, 1, 1) keeps the values version 0 computed, which
	// version 1 computes differently, as in a map carried over from an older
	// release.
	n.ceph("osd", "crush", "set-tunable", "straw_calc_version", "1")
	if differ := n.compareCRUSH("straw bucket, values of straw_calc_version 0 kept"); len(differ) == 0 {
		t.Fatal("no bucket keeps straw values that differ from a recomputation")
	}
	n.ceph("osd", "crush", "reweight", "osd.4", "0.9")
	n.compareCRUSH("straw bucket, straw_calc_version 1")
	n.ceph("osd", "crush", "tunables", "optimal")
	n.compareCRUSH("straw bucket, optimal")
}

// compareCRUSH converts the MON's CRUSH dump and compares every rule with
// crushtool on the MON's binary map.
func (n *native) compareCRUSH(label string) []crush.ItemID {
	t := n.t
	t.Helper()
	sec := splitSections(n.shell(`ceph osd getcrushmap -o /tmp/crush.bin >/dev/null 2>&1
echo '@@crush'; crushtool -i /tmp/crush.bin --dump
echo; echo '@@bin'; base64 -w0 /tmp/crush.bin; echo
`))
	bin, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sec["bin"])))
	if err != nil {
		t.Fatalf("%s: crush map: %v", label, err)
	}
	cm, differ, err := convert.CRUSHStored(sec["crush"], bin)
	if err != nil {
		t.Fatalf("%s: convert: %v", label, err)
	}
	m, err := crush.NewMap(cm.Spec)
	if err != nil {
		t.Fatalf("%s: NewMap: %v", label, err)
	}
	algs := map[crush.Algorithm]int{}
	for _, b := range cm.Spec.Buckets {
		algs[b.Algorithm]++
	}
	t.Logf("%s: buckets by algorithm %v, %d rules, tunables %+v, %d choose_args sets, stored data differs from the derivation in buckets %v",
		label, algs, len(cm.Spec.Rules), cm.Spec.Tunables, len(cm.Spec.ChooseArgs), differ)
	var script strings.Builder
	for _, r := range cm.Spec.Rules {
		reps := []int{1, 2, 3, 4}
		if r.Type != crush.Replicated {
			reps = []int{3, 6}
		}
		for _, nr := range reps {
			for _, w := range []string{"", "--weight 2 0 --weight 3 0.5"} {
				args := strings.TrimSpace(fmt.Sprintf("--rule %d --num-rep %d --min-x 0 --max-x 1023 %s", r.ID, nr, w))
				fmt.Fprintf(&script, "echo '# %s'\n", args)
				// With 2>&1 crushtool can lose mappings; see testdata/v1/gen.sh.
				fmt.Fprintf(&script, "crushtool -i /tmp/crush.bin --test --show-mappings %s | grep '^CRUSH rule'\n", args)
			}
		}
	}
	out := n.shell(script.String())
	t.Run(label, func(t *testing.T) {
		compareMappings(t, m, cm, bytes.NewReader(out))
	})
	return differ
}
