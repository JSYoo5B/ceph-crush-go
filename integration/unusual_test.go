package integration

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/integration/convert"
	"github.com/JSYoo5B/ceph-crush-go/osdmap"
)

// TestUnusualMaps decodes maps that the CRUSH compiler refuses to write and
// compares them with stock crushtool, which executes most of them. Only the
// rules listed here are refused. Everything else, including the other rules
// of the same map, must give the stock mappings. CEPH_CRUSH_UNUSUAL_DIR
// selects the output of testdata/unusual/gen.sh for another release.
func TestUnusualMaps(t *testing.T) {
	refused := map[string]string{
		"unknown-op":             "--rule 1 ",
		"future-op":              "--rule 1 ",
		"msr-op-in-classic-rule": "--rule 1 ",
		"unknown-rule-type":      "--rule 1 ",
		"future-rule-type":       "--rule 1 ",
		"msr-take-missing":       "--rule 2 ", // stock crashes
	}
	dir := os.Getenv("CEPH_CRUSH_UNUSUAL_DIR")
	if dir == "" {
		dir = filepath.Join("testdata", "unusual")
	}
	version, err := os.ReadFile(filepath.Join(dir, "version.txt"))
	if err != nil {
		t.Fatal(err)
	}
	release, err := runningRelease(readReleases(t), "", string(version))
	if err != nil {
		t.Fatal(err)
	}
	// Rule 0 runs once and rule 1 twice. Rule 2 requires MSR.
	wantRuns, wantCases := 3, 12
	if release.MSR {
		wantRuns++
		wantCases++ // msr-take-missing
	}
	cases, err := filepath.Glob(filepath.Join(dir, "cases", "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != wantCases {
		t.Fatalf("%d cases under %s, want %d", len(cases), dir, wantCases)
	}
	for _, c := range cases {
		name := filepath.Base(c)
		t.Run(name, func(t *testing.T) {
			bin, err := os.ReadFile(filepath.Join(c, "map.bin"))
			if err != nil {
				t.Fatal(err)
			}
			m, err := osdmap.DecodeCRUSH(bin)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(c, "mappings.txt"))
			if err != nil {
				t.Fatal(err)
			}
			// Every device is in a bucket, so crushtool starts with all in.
			var in convert.CRUSHMap
			in.Spec.MaxDevices = m.MaxDevices()
			in.InBucket = slices.Repeat([]bool{true}, int(m.MaxDevices()))
			sections := strings.Split(string(raw), "# ")[1:]
			for _, section := range sections {
				header, _, _ := strings.Cut(section, "\n")
				a := parseArgs(t, header, in)
				if r := refused[name]; r != "" && strings.HasPrefix(header, r) {
					if got, err := m.Execute(crush.RuleID(a.rule), 0, a.numRep, a.weights, 0); got != nil || !errors.Is(err, crush.ErrUnsupported) {
						t.Errorf("%s: got %v, %v, want ErrUnsupported", header, got, err)
					}
					continue
				}
				in.Spec.Rules = []crush.Rule{{ID: crush.RuleID(a.rule)}}
				compareMappings(t, m, in, strings.NewReader("# "+section))
			}
			if len(sections) != wantRuns {
				t.Errorf("%d argument sets, want %d", len(sections), wantRuns)
			}
		})
	}
}
