package integration

import (
	"bufio"
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/integration/convert"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// parseSet parses an OSD set printed as [1,2,2147483647].
func parseSet(t *testing.T, s string) []placement.OSD {
	t.Helper()
	s = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(s), "["), "]")
	out := []placement.OSD{}
	if s == "" {
		return out
	}
	for _, f := range strings.Split(s, ",") {
		v, err := strconv.ParseInt(f, 10, 32)
		if err != nil {
			t.Fatalf("OSD set %q: %v", s, err)
		}
		out = append(out, placement.OSD(v))
	}
	return out
}

// primary converts a stock primary, -1 when there is none.
func primary(v int64) placement.OSD {
	if v == -1 {
		return placement.NoOSD
	}
	return placement.OSD(v)
}

var pgDumpLine = regexp.MustCompile(`^(\S+) raw \((\[[^\]]*\]), p(-?\d+)\) up \((\[[^\]]*\]), p(-?\d+)\) acting \((\[[^\]]*\]), p(-?\d+)\)`)

// comparePGDump compares lines such as
// "1.0 raw ([0,2,1], p0) up ([0,2,1], p0) acting ([0,2,1], p0)".
func comparePGDump(t *testing.T, c *placement.Cluster, out []byte) {
	t.Helper()
	sc := bufio.NewScanner(bytes.NewReader(out))
	count, failures := 0, 0
	for sc.Scan() {
		line := sc.Text()
		if !strings.Contains(line, " raw (") {
			continue
		}
		f := pgDumpLine.FindStringSubmatch(line)
		if f == nil {
			t.Fatalf("unparsed line %q", line)
		}
		id, raw, up, acting := f[1], f[2], f[4], f[6]
		var rawP, upP, actP int64
		for i, dst := range []*int64{&rawP, &upP, &actP} {
			v, err := strconv.ParseInt(f[3+2*i], 10, 64)
			if err != nil {
				t.Fatalf("%q: %v", line, err)
			}
			*dst = v
		}
		pg, err := convert.PGID(id)
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.Map(pg)
		count++
		wantRaw := parseSet(t, raw)
		want := placement.Mapping{
			Epoch: c.Epoch(), PG: pg, Raw: wantRaw,
			Up: parseSet(t, up), UpPrimary: primary(upP),
			Acting: parseSet(t, acting), ActingPrimary: primary(actP),
		}
		rawPrimary := placement.NoOSD
		for _, o := range got.Raw {
			if o != placement.NoOSD {
				rawPrimary = o
				break
			}
		}
		if err != nil || !mappingEqual(got, want) || rawPrimary != primary(rawP) {
			failures++
			if failures <= 10 {
				t.Errorf("PG %s: got %+v (err %v), want %+v raw primary %d", id, got, err, want, rawP)
			}
		}
	}
	if count == 0 {
		t.Fatal("no PG lines")
	}
	if failures > 0 {
		t.Errorf("%d of %d PGs differ", failures, count)
	}
	t.Logf("%d PGs compared", count)
}

// mappingEqual checks the fields in the osdmaptool PG dump. The client's
// primary shard is checked separately against librados.
func mappingEqual(a, b placement.Mapping) bool {
	return a.Epoch == b.Epoch && a.PG == b.PG && slices.Equal(a.Raw, b.Raw) &&
		slices.Equal(a.Up, b.Up) && a.UpPrimary == b.UpPrimary &&
		slices.Equal(a.Acting, b.Acting) && a.ActingPrimary == b.ActingPrimary
}

// compareObjects compares lines such as "3  object 'obj-0' -> 3.1f -> [0,2]",
// the pool ID prefixed by the test script.
func compareObjects(t *testing.T, c *placement.Cluster, out []byte) {
	t.Helper()
	sc := bufio.NewScanner(bytes.NewReader(out))
	count := 0
	for sc.Scan() {
		var pool int64
		var name, pgid, set string
		line := strings.ReplaceAll(sc.Text(), "'", " ")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if _, err := fmt.Sscanf(line, "%d object %s -> %s -> %s", &pool, &name, &pgid, &set); err != nil {
			t.Fatalf("%q: %v", sc.Text(), err)
		}
		want, err := convert.PGID(pgid)
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.ObjectToPG(placement.Locator{Pool: placement.PoolID(pool)}, name)
		if err != nil || got != want {
			t.Errorf("object %s in pool %d: got %v (err %v), want %v", name, pool, got, err, want)
			continue
		}
		m, err := c.Map(got)
		if err != nil || !slices.Equal(m.Acting, parseSet(t, set)) {
			t.Errorf("object %s: acting %v (err %v), want %s", name, m.Acting, err, set)
		}
		count++
	}
	if count == 0 {
		t.Fatal("no object lines")
	}
	t.Logf("%d objects compared", count)
}
