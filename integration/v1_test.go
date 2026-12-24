package integration

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/integration/convert"
)

// TestV1Vectors replays stock crushtool mappings. The committed cases
// use the Tentacle image pinned in testdata/v1/gen.sh. Set CEPH_CRUSH_V1_DIR
// to the script's OUT directory to replay another release or a wider range.
// Fixed straw2 inputs remain the same when MAX_X changes.
func TestV1Vectors(t *testing.T) {
	dir := os.Getenv("CEPH_CRUSH_V1_DIR")
	if dir == "" {
		dir = filepath.Join("testdata", "v1")
	}
	cases, err := filepath.Glob(filepath.Join(dir, "cases", "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatalf("no V1 vectors under %s", dir)
	}
	for _, c := range cases {
		t.Run(filepath.Base(c), func(t *testing.T) {
			v, differ := loadCase(t, c)
			if len(differ) > 0 {
				t.Logf("stored bucket data differs from the derivation in buckets %v", differ)
			}
			m, err := crush.NewMap(v.Spec)
			if err != nil {
				t.Fatalf("NewMap: %v", err)
			}
			checkMappings(t, m, v, filepath.Join(c, "mappings.txt"))
		})
	}
}

// loadCase converts the dump.json of a case with the bucket data its
// map.bin stores.
func loadCase(t *testing.T, dir string) (convert.CRUSHMap, []crush.ItemID) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "dump.json"))
	if err != nil {
		t.Fatal(err)
	}
	bin, err := os.ReadFile(filepath.Join(dir, "map.bin"))
	if err != nil {
		t.Fatal(err)
	}
	cm, differ, err := convert.CRUSHStored(raw, bin)
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	// Only the class shadow buckets, which stock builds by adding items one
	// at a time, may store data that the derivation from item weights does
	// not give; for every other bucket the derivation helpers must agree.
	var names struct {
		Buckets []struct {
			ID   int32  `json:"id"`
			Name string `json:"name"`
		} `json:"buckets"`
	}
	if err := json.Unmarshal(raw, &names); err != nil {
		t.Fatal(err)
	}
	name := map[crush.ItemID]string{}
	for _, b := range names.Buckets {
		name[crush.ItemID(b.ID)] = b.Name
	}
	for _, id := range differ {
		if !strings.Contains(name[id], "~") {
			t.Errorf("bucket %d (%s) stores data the derivation does not give", id, name[id])
		}
	}
	return cm, differ
}

// testArgs holds what a tests.txt line sets.
type testArgs struct {
	numRep     int
	minX, maxX int64
	rule       int64 // -1 for every rule
	weights    []uint32
}

// parseArgs mirrors crushtool's weight conversion. A device starts fully
// in only if a bucket contains it. Round each override to float32 before
// converting to fixed point, then clamp it to the device weight range.
func parseArgs(t *testing.T, line string, in convert.CRUSHMap) testArgs {
	t.Helper()
	a := testArgs{minX: -1, maxX: -1, rule: -1, weights: make([]uint32, in.Spec.MaxDevices)}
	for i := range a.weights {
		if in.InBucket[i] {
			a.weights[i] = 0x10000
		}
	}
	f := strings.Fields(line)
	for i := 0; i < len(f); i++ {
		switch f[i] {
		case "--num-rep":
			a.numRep, _ = strconv.Atoi(f[i+1])
			i++
		case "--weight":
			dev, _ := strconv.Atoi(f[i+1])
			v, _ := strconv.ParseFloat(f[i+2], 64)
			w := int32(float32(v) * 0x10000)
			w = max(0, min(w, 0x10000))
			if dev < len(a.weights) {
				a.weights[dev] = uint32(w)
			}
			i += 2
		case "--min-x", "--max-x", "--rule":
			v, err := strconv.ParseInt(f[i+1], 10, 64)
			if err != nil {
				t.Fatalf("%q: %v", line, err)
			}
			*map[string]*int64{"--min-x": &a.minX, "--max-x": &a.maxX, "--rule": &a.rule}[f[i]] = v
			i++
		default:
			t.Fatalf("unhandled crushtool argument %q", f[i])
		}
	}
	if a.numRep == 0 {
		t.Fatalf("no --num-rep in %q", line)
	}
	if a.minX < 0 || a.maxX < a.minX {
		t.Fatalf("no input range in %q", line)
	}
	return a
}

func checkMappings(t *testing.T, m *crush.Map, in convert.CRUSHMap, path string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	compareMappings(t, m, in, f)
}

// compareMappings reads crushtool --show-mappings output, each group headed
// by a "# <crushtool arguments>" line, and compares every mapping with
// Map.Execute under the same arguments. crushtool selects choose_args
// index 0, falling back to -1 when absent. Every rule must have a line for each
// input in the range, so that output lost by a generator is not taken for a
// match.
func compareMappings(t *testing.T, m *crush.Map, in convert.CRUSHMap, r io.Reader) {
	t.Helper()
	var args *testArgs
	var header string
	next := map[int64]int64{} // the input expected next, by rule
	checkComplete := func() {
		t.Helper()
		if args == nil {
			return
		}
		for _, rule := range in.Spec.Rules {
			id := int64(rule.ID)
			if args.rule >= 0 && args.rule != id {
				continue
			}
			if x, ok := next[id]; !ok || x != args.maxX+1 {
				t.Errorf("%q: rule %d has no mapping for x %d", header, id, max(x, args.minX))
			}
		}
	}
	lines, failures := 0, 0
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		if rest, ok := strings.CutPrefix(line, "# "); ok {
			checkComplete()
			a := parseArgs(t, rest, in)
			args, header = &a, rest
			clear(next)
			continue
		}
		var rule, x int64
		var list string
		if _, err := fmt.Sscanf(line, "CRUSH rule %d x %d %s", &rule, &x, &list); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if args == nil {
			t.Fatalf("mapping before an argument header: %q", line)
		}
		if want, ok := next[rule]; ok && x != want || !ok && x != args.minX {
			t.Fatalf("%q: rule %d jumps to x %d", header, rule, x)
		}
		next[rule] = x + 1
		want := parseList(t, list)
		got, err := m.Execute(crush.RuleID(rule), uint32(x), args.numRep, args.weights, 0)
		lines++
		if err != nil || !slices.Equal(got, want) {
			failures++
			if failures <= 10 {
				t.Errorf("rule %d x %d num_rep %d: got %v (err %v), want %v", rule, x, args.numRep, got, err, want)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	checkComplete()
	if lines == 0 {
		t.Fatal("no mappings")
	}
	if failures > 0 {
		t.Errorf("%d of %d mappings differ", failures, lines)
	}
}

func parseList(t *testing.T, s string) []crush.ItemID {
	t.Helper()
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	out := []crush.ItemID{}
	if s == "" {
		return out
	}
	for _, f := range strings.Split(s, ",") {
		v, err := strconv.ParseInt(f, 10, 32)
		if err != nil {
			t.Fatalf("item %q: %v", f, err)
		}
		out = append(out, crush.ItemID(v))
	}
	return out
}
