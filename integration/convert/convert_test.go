package convert

import (
	"encoding/binary"
	"encoding/json"
	"slices"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

func TestPGID(t *testing.T) {
	good := map[string]placement.PG{
		"1.0":   {Pool: 1, Seed: 0},
		"12.1f": {Pool: 12, Seed: 0x1f},
	}
	for in, want := range good {
		got, err := PGID(in)
		if err != nil || got != want {
			t.Errorf("PGID(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "1", "-1.0", "1.g", "x.0"} {
		if _, err := PGID(in); err == nil {
			t.Errorf("PGID(%q) accepted", in)
		}
	}
}

func TestShardSet(t *testing.T) {
	for in, want := range map[string][]placement.Shard{"{}": nil, "{1}": {1}, "{1,2,3}": {1, 2, 3}} {
		got, err := ShardSet(in)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("ShardSet(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "1", "{a}", "{1,", "{128}"} {
		if _, err := ShardSet(in); err == nil {
			t.Errorf("ShardSet(%q) accepted", in)
		}
	}
}

func TestFixed(t *testing.T) {
	// The MON truncates 0.9 to 58982 units and dumps the stored fraction.
	for f, want := range map[float64]uint32{0.899993896484375: 58982, 0.123443603515625: 8090, 1: 0x10000, 0: 0} {
		got, err := Fixed(f)
		if err != nil || got != want {
			t.Errorf("Fixed(%v) = %d, %v", f, got, err)
		}
	}
	for _, f := range []float64{0.9, -1, 1e12} {
		if _, err := Fixed(f); err == nil {
			t.Errorf("Fixed(%v) accepted", f)
		}
	}
}

// TestStoredBuckets reads a hand-built binary map with an empty bucket slot,
// a straw bucket and a tree bucket.
func TestStoredBuckets(t *testing.T) {
	var b []byte
	u32 := func(v uint32) { b = binary.LittleEndian.AppendUint32(b, v) }
	u32(crushMagic)
	u32(3) // max_buckets
	u32(0) // max_rules
	u32(4) // max_devices
	u32(0) // empty slot
	u32(uint32(crush.Straw))
	u32(uint32(0xfffffffe)) // id -2
	b = binary.LittleEndian.AppendUint16(b, 1)
	b = append(b, byte(crush.Straw), 0)
	u32(0x20000)
	u32(2)
	u32(0)
	u32(1)
	u32(0x10000)
	u32(0x15555)
	u32(0x10000)
	u32(0x14a7e)
	u32(uint32(crush.Tree))
	u32(uint32(0xfffffffd)) // id -3
	b = binary.LittleEndian.AppendUint16(b, 1)
	b = append(b, byte(crush.Tree), 0)
	u32(0x10000)
	u32(1)
	u32(2)
	b = append(b, 2)
	u32(0x10000)
	u32(0x10000)
	got, err := StoredBuckets(b)
	if err != nil {
		t.Fatal(err)
	}
	s := got[-2]
	if s.Algorithm != crush.Straw || !slices.Equal(s.Items, []crush.ItemID{0, 1}) ||
		!slices.Equal(s.StrawValues, []uint32{0x15555, 0x14a7e}) {
		t.Fatalf("straw bucket %+v", s)
	}
	if tr := got[-3]; !slices.Equal(tr.TreeNodeWeights, []uint32{0x10000, 0x10000}) {
		t.Fatalf("tree bucket %+v", tr)
	}
	if _, err := StoredBuckets(b[:len(b)-3]); err == nil {
		t.Fatal("truncated map accepted")
	}
}

// TestReadStoredOSDs reads a hand-built OSDMap start with one pool, one pool
// name and three OSDs, the last removed with its in-weight kept.
func TestReadStoredOSDs(t *testing.T) {
	var b []byte
	u8 := func(v uint8) { b = append(b, v) }
	u32 := func(v uint32) { b = binary.LittleEndian.AppendUint32(b, v) }
	u64 := func(v uint64) { b = binary.LittleEndian.AppendUint64(b, v) }
	u8(8)
	u8(7)
	u32(0) // outer length, not read
	u8(10)
	u8(1)
	u32(0)                             // client data length, not read
	b = append(b, make([]byte, 16)...) // fsid
	u32(42)                            // epoch
	u64(0)                             // created
	u64(0)                             // modified
	u32(1)                             // pools
	u64(3)
	u8(32)
	u8(5)
	u32(5)
	b = append(b, 1, 2, 3, 4, 5)
	u32(1) // pool names
	u64(3)
	u32(3)
	b = append(b, "rbd"...)
	u32(3) // pool_max
	u32(0) // flags
	u32(3) // max_osd
	u32(3)
	u32(osdExists | 2)
	u32(osdExists)
	u32(0)
	u32(3)
	u32(0x10000)
	u32(0)
	u32(0x8000)
	s, err := ReadStoredOSDs(b)
	if err != nil {
		t.Fatal(err)
	}
	if s.Epoch != 42 || s.MaxOSD != 3 || !slices.Equal(s.Weights, []uint32{0x10000, 0, 0x8000}) || s.State[2] != 0 {
		t.Fatalf("got %+v", s)
	}
	if _, err := ReadStoredOSDs(b[:len(b)-2]); err == nil {
		t.Fatal("truncated map accepted")
	}
}

func TestClassicTunablesWithoutMSR(t *testing.T) {
	const dump = `{
		"tunables": {
			"choose_local_tries": 0, "choose_local_fallback_tries": 0,
			"choose_total_tries": 50, "chooseleaf_descend_once": 1,
			"chooseleaf_vary_r": 1, "chooseleaf_stable": 1,
			"straw_calc_version": 1, "allowed_bucket_algs": 54
		},
		"rules": [{"rule_id": 0, "type": 1}]
	}`
	var d crushDump
	if err := json.Unmarshal([]byte(dump), &d); err != nil {
		t.Fatal(err)
	}
	got, err := d.tunables()
	if err != nil {
		t.Fatal(err)
	}
	if got.MSRDescents != 100 || got.MSRCollisionTries != 100 {
		t.Fatalf("legacy defaults: %+v", got)
	}
	for _, key := range []string{"msr_descents", "msr_collision_tries"} {
		d.Tunables[key] = json.RawMessage("100")
		if _, err := d.tunables(); err == nil {
			t.Errorf("accepted only %s", key)
		}
		delete(d.Tunables, key)
	}
	for _, typ := range []crush.RuleType{crush.MSRFirstN, crush.MSRIndep} {
		*d.Rules[0].Type = uint8(typ)
		if _, err := d.tunables(); err == nil {
			t.Errorf("accepted rule type %d without MSR tunables", typ)
		}
	}
}
