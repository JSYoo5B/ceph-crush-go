package integration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/integration/convert"
	"github.com/JSYoo5B/ceph-crush-go/osdmap"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// recordedMap is what stock tools stored for one epoch. See
// testdata/osdmap/gen.sh.
type recordedMap struct {
	full, inc, dump, pgs []byte
	crushDump            []byte // of this or the last epoch that changed it
}

// readRecordedMaps loads vectors.tar.gz of one release, indexed by epoch.
func readRecordedMaps(tb testing.TB, path string) map[uint32]*recordedMap {
	tb.Helper()
	f, err := os.Open(path)
	if err != nil {
		tb.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		tb.Fatal(err)
	}
	out := map[uint32]*recordedMap{}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			tb.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		kind, name := filepath.Split(filepath.Clean(h.Name))
		n, err := strconv.ParseUint(strings.TrimSuffix(name, filepath.Ext(name)), 10, 32)
		if err != nil {
			tb.Fatalf("%s: %s: %v", path, h.Name, err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			tb.Fatal(err)
		}
		m := out[uint32(n)]
		if m == nil {
			m = &recordedMap{}
			out[uint32(n)] = m
		}
		switch filepath.Base(kind) {
		case "full":
			m.full = data
		case "inc":
			m.inc = data
		case "dump":
			m.dump = data
		case "pgs":
			m.pgs = data
		case "crush":
			m.crushDump = data
		}
	}
	return out
}

// TestOSDMapVectors decodes every recorded map and compares it with the stock
// dump and the placement osdmaptool computed from the same bytes. It then
// applies each incremental to the previous epoch and requires the result to
// equal the decoded full map, including unexported state.
// CEPH_CRUSH_OSDMAP_DIR selects other recordings.
func TestOSDMapVectors(t *testing.T) {
	dir := os.Getenv("CEPH_CRUSH_OSDMAP_DIR")
	if dir == "" {
		dir = filepath.Join("testdata", "osdmap")
	}
	archives, err := filepath.Glob(filepath.Join(dir, "*", "vectors.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if len(archives) == 0 {
		t.Fatalf("no OSDMap vectors under %s", dir)
	}
	for _, path := range archives {
		t.Run(filepath.Base(filepath.Dir(path)), func(t *testing.T) {
			t.Parallel()
			checkRecordedMaps(t, readRecordedMaps(t, path))
		})
	}
}

func checkRecordedMaps(t *testing.T, recorded map[uint32]*recordedMap) {
	epochs := make([]uint32, 0, len(recorded))
	for e, m := range recorded {
		if len(m.full) > 0 {
			epochs = append(epochs, e)
		}
	}
	slices.Sort(epochs)
	var prev *osdmap.Snapshot // by updates where possible
	var crushDump []byte
	decoded, applied := 0, 0
	for _, epoch := range epochs {
		m := recorded[epoch]
		if len(m.crushDump) > 0 {
			crushDump = m.crushDump
		}
		var d stockDump
		if err := json.Unmarshal(m.dump, &d); err != nil {
			t.Fatalf("epoch %d dump: %v", epoch, err)
		}
		id := osdmap.Identity{FSID: parseFSID(t, d.FSID), Epoch: epoch}
		if got, err := osdmap.Inspect(m.full); err != nil || got != id {
			t.Fatalf("epoch %d: Inspect %v, %v", epoch, got, err)
		}
		full, err := osdmap.Decode(m.full, id)
		if err != nil {
			t.Fatalf("epoch %d: %v", epoch, err)
		}
		decoded++
		compareDump(t, epoch, full, d, m.full)
		if len(m.pgs) > 0 {
			comparePGDump(t, full.Placement(), livePoolSpec(full).Pools, m.pgs)
		} else if len(full.PoolIDs()) > 0 {
			t.Errorf("epoch %d: no stock placement recorded", epoch)
		}
		if len(crushDump) == 0 {
			t.Fatalf("epoch %d: no CRUSH dump", epoch)
		}
		compareCRUSHDump(t, epoch, full, crushDump, m.full)

		if prev != nil && prev.Identity().Epoch+1 == epoch && len(m.inc) > 0 {
			next, err := prev.Apply(m.inc, id)
			if err != nil {
				t.Fatalf("update to epoch %d: %v", epoch, err)
			}
			if !reflect.DeepEqual(next, full) {
				t.Errorf("epoch %d: the updated snapshot differs from the full map", epoch)
				next = full
			}
			applied++
			prev = next
		} else {
			prev = full
		}
		if t.Failed() {
			t.Fatalf("stopped at epoch %d", epoch)
		}
	}
	t.Logf("%d full maps, %d updates, epochs %d to %d", decoded, applied, epochs[0], epochs[len(epochs)-1])
	if applied == 0 {
		t.Error("no update was applied")
	}
}

// compareCRUSHDump requires the embedded CRUSH map to equal the one built from
// the stock dump. Bucket data the dump omits comes from the independent reader
// in package convert.
func compareCRUSHDump(t *testing.T, epoch uint32, s *osdmap.Snapshot, dump, full []byte) {
	t.Helper()
	bin, err := convert.StoredCRUSH(full)
	if err != nil {
		t.Fatalf("epoch %d: %v", epoch, err)
	}
	v, _, err := convert.CRUSHStored(dump, bin)
	if err != nil {
		t.Fatalf("epoch %d CRUSH dump: %v", epoch, err)
	}
	// The dump also lists devices that have a name but no bucket yet. Stock
	// Ceph derives the limit from buckets when it decodes a map.
	v.Spec.MaxDevices = 0
	for _, b := range v.Spec.Buckets {
		for _, item := range b.Items {
			v.Spec.MaxDevices = max(v.Spec.MaxDevices, int32(item)+1)
		}
	}
	want, err := crush.NewMap(v.Spec)
	if err != nil {
		t.Fatalf("epoch %d CRUSH dump: %v", epoch, err)
	}
	if !reflect.DeepEqual(s.CRUSH(), want) {
		t.Errorf("epoch %d: CRUSH map differs from the stock dump", epoch)
	}
}

// parseFSID reads the hyphenated form of stock dumps.
func parseFSID(t *testing.T, s string) osdmap.FSID {
	t.Helper()
	var id osdmap.FSID
	b, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	if err != nil || len(b) != len(id) {
		t.Fatalf("FSID %q", s)
	}
	copy(id[:], b)
	return id
}

// stockDump lists the request metadata of an osdmaptool JSON dump. The
// placement fields are read by package convert.
type stockDump struct {
	clientPools bool // compare with version 14 pools delivered by the MON

	Epoch    uint32                       `json:"epoch"`
	FSID     string                       `json:"fsid"`
	Flags    uint32                       `json:"flags_num"`
	Release  string                       `json:"require_osd_release"`
	MaxOSD   int                          `json:"max_osd"`
	Profiles map[string]map[string]string `json:"erasure_code_profiles"`
	Pools    []struct {
		ID             int64     `json:"pool"`
		Name           string    `json:"pool_name"`
		Type           uint8     `json:"type"`
		Size           uint8     `json:"size"`
		MinSize        uint8     `json:"min_size"`
		Rule           int32     `json:"crush_rule"`
		ObjectHash     uint8     `json:"object_hash"`
		Flags          uint64    `json:"flags"`
		PGNum          uint32    `json:"pg_num"`
		PGPNum         uint32    `json:"pg_placement_num"`
		PGNumPending   uint32    `json:"pg_num_pending"`
		StripeWidth    uint32    `json:"stripe_width"`
		Profile        string    `json:"erasure_code_profile"`
		TierOf         int64     `json:"tier_of"`
		ReadTier       int64     `json:"read_tier"`
		WriteTier      int64     `json:"write_tier"`
		Resend         dumpEpoch `json:"last_force_op_resend"`
		ResendNautilus dumpEpoch `json:"last_force_op_resend_prenautilus"`
		ResendLuminous dumpEpoch `json:"last_force_op_resend_preluminous"`
		SnapSeq        uint64    `json:"snap_seq"`
		Snaps          []struct {
			ID    uint64 `json:"snapid"`
			Name  string `json:"name"`
			Stamp string `json:"stamp"`
		} `json:"pool_snaps"`
		NonPrimary   string `json:"nonprimary_shards"`
		DataShards   uint8  `json:"ec_data_shard_count"`
		CodingShards uint8  `json:"ec_coding_shard_count"`
	} `json:"pools"`
	OSDs []struct {
		ID       int32    `json:"osd"`
		Up       int      `json:"up"`
		Weight   float64  `json:"weight"`
		Affinity float64  `json:"primary_affinity"`
		State    []string `json:"state"`
		Public   struct {
			Addrs []struct {
				Type  string `json:"type"`
				Addr  string `json:"addr"`
				Nonce uint32 `json:"nonce"`
			} `json:"addrvec"`
		} `json:"public_addrs"`
	} `json:"osds"`
}

// dumpEpoch accepts an epoch printed as a number or a string.
type dumpEpoch uint32

func (e *dumpEpoch) UnmarshalJSON(b []byte) error {
	v, err := strconv.ParseUint(strings.Trim(string(b), `"`), 10, 32)
	*e = dumpEpoch(v)
	return err
}

func compareDump(t *testing.T, epoch uint32, s *osdmap.Snapshot, d stockDump, raw []byte) {
	t.Helper()
	check := func(what string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("epoch %d: %s: got %v, stock %v", epoch, what, got, want)
		}
	}
	check("flags", uint32(s.Flags()), d.Flags)
	check("required release", s.RequiredRelease(), readReleases(t)[d.Release].Number)
	check("max_osd", s.MaxOSD(), d.MaxOSD)
	for name, want := range d.Profiles {
		got, _ := s.ErasureCodeProfile(name)
		check("profile "+name, got, want)
	}

	check("pool count", len(s.PoolIDs()), len(d.Pools))
	for _, p := range d.Pools {
		id := placement.PoolID(p.ID)
		want := osdmap.Pool{
			Name: p.Name, Flags: osdmap.PoolFlags(p.Flags), MinSize: p.MinSize, PGNumPending: p.PGNumPending,
			StripeWidth: p.StripeWidth, ErasureCodeProfile: p.Profile,
			TierOf: placement.PoolID(p.TierOf), ReadTier: placement.PoolID(p.ReadTier), WriteTier: placement.PoolID(p.WriteTier),
			LastForceResend: uint32(p.Resend), LastForceResendPreNautilus: uint32(p.ResendNautilus),
			LastForceResendPreLuminous: uint32(p.ResendLuminous), SnapSeq: p.SnapSeq,
		}
		if d.clientPools {
			want.MissingMergeAndResend = true
			want.PGNumPending = p.PGNum
			want.LastForceResend, want.LastForceResendPreNautilus, want.LastForceResendPreLuminous = 0, 0, 0
		}
		want.Pool = placement.Pool{
			ID: id, Type: placement.PoolType(p.Type), Size: p.Size, Rule: crush.RuleID(p.Rule), PGNum: p.PGNum, PGPNum: p.PGPNum,
			ObjectHash: placement.StringHash(p.ObjectHash),
			HashPSPool: p.Flags&uint64(osdmap.PoolHashPSPool) != 0, ECOptimizations: p.Flags&uint64(osdmap.PoolECOptimizations) != 0,
		}
		for _, sn := range p.Snaps {
			stamp, err := time.Parse("2006-01-02T15:04:05.000000-0700", sn.Stamp)
			if err != nil {
				t.Fatalf("epoch %d pool %d snapshot %d: %v", epoch, id, sn.ID, err)
			}
			want.Snaps = append(want.Snaps, osdmap.PoolSnap{ID: sn.ID, Name: sn.Name, CreatedAt: stamp.UTC()})
		}
		if p.NonPrimary != "" {
			shards, err := convert.ShardSet(p.NonPrimary)
			if err != nil {
				t.Fatal(err)
			}
			want.NonPrimaryShards = shards
		}
		// The dump prints an absent count as zero, which no pool stores. It
		// omits the shard mapping. Umbrella stores the one of the profile
		// when it sets the split_reads flag. An existing pool has neither
		// after the upgrade until its EC optimizations are set again.
		if !d.clientPools {
			want.DataShards = osdmap.ShardCount{N: p.DataShards, Stored: p.DataShards != 0}
			want.CodingShards = osdmap.ShardCount{N: p.CodingShards, Stored: p.CodingShards != 0}
		}
		if want.ECOptimizations && want.Flags&osdmap.PoolSplitReads != 0 {
			want.ShardMapping = profileMapping(d.Profiles[p.Profile]["mapping"])
		}
		got, _ := s.Pool(id)
		byName, _ := s.PoolByName(p.Name)
		check("pool "+p.Name, byName, got)
		for i, sn := range got.Snaps {
			// Stock JSON truncates to microseconds. Check all nine digits
			// against the binary record before comparing the dump.
			record := binary.LittleEndian.AppendUint64(nil, sn.ID)
			record = binary.LittleEndian.AppendUint32(record, uint32(sn.CreatedAt.Unix()))
			record = binary.LittleEndian.AppendUint32(record, uint32(sn.CreatedAt.Nanosecond()))
			record = binary.LittleEndian.AppendUint32(record, uint32(len(sn.Name)))
			if !bytes.Contains(raw, append(record, sn.Name...)) {
				t.Errorf("epoch %d pool %d: snapshot %+v absent from stock map", epoch, id, sn)
			}
			got.Snaps[i].CreatedAt = sn.CreatedAt.Truncate(time.Microsecond)
		}
		check(fmt.Sprintf("pool %d", id), got, want)
	}

	existing := map[placement.OSD]bool{}
	for _, o := range d.OSDs {
		id := placement.OSD(o.ID)
		existing[id] = true
		got, _ := s.OSD(id)
		weight, err := convert.Fixed(o.Weight)
		if err != nil {
			t.Fatal(err)
		}
		affinity, err := convert.Fixed(o.Affinity)
		if err != nil {
			t.Fatal(err)
		}
		check(fmt.Sprintf("osd.%d", id), got.OSDState,
			placement.OSDState{Exists: true, Up: o.Up != 0, Weight: weight, PrimaryAffinity: affinity})
		check(fmt.Sprintf("osd.%d state", id), stateNames(got.StateBits), slices.Sorted(slices.Values(o.State)))
		var addrs []osdmap.Addr
		for _, a := range o.Public.Addrs {
			ap, err := netip.ParseAddrPort(a.Addr)
			if err != nil {
				t.Fatalf("epoch %d: osd.%d address %q: %v", epoch, id, a.Addr, err)
			}
			kind := map[string]osdmap.AddrType{"none": osdmap.AddrNone, "v1": osdmap.AddrLegacy, "v2": osdmap.AddrMsgr2, "any": osdmap.AddrAny}[a.Type]
			addrs = append(addrs, osdmap.Addr{Type: kind, Nonce: a.Nonce, AddrPort: ap})
		}
		check(fmt.Sprintf("osd.%d addresses", id), got.Addrs, addrs)
	}
	for i := range s.MaxOSD() {
		if o, _ := s.OSD(placement.OSD(i)); o.Exists && !existing[placement.OSD(i)] {
			t.Errorf("epoch %d: osd.%d exists only in the snapshot", epoch, i)
		}
	}
}

// profileMapping returns the shard of each chunk for the mapping setting of an
// erasure code profile: D marks a data shard, anything else a coding shard,
// and data chunks come first. The rule was determined from
// src/erasure-code/ErasureCode.cc.
func profileMapping(setting string) []placement.Shard {
	var data, coding []placement.Shard
	for i, c := range setting {
		if c == 'D' {
			data = append(data, placement.Shard(i))
		} else {
			coding = append(coding, placement.Shard(i))
		}
	}
	return append(data, coding...)
}

// stateNames returns the sorted names stock dumps print for OSD state bits,
// as defined in src/include/rados.h.
func stateNames(bits uint32) []string {
	names := []string{"exists", "up", "autoout", "new", "full", "nearfull", "backfillfull",
		"destroyed", "noup", "nodown", "noin", "noout", "stop"}
	var out []string
	for i, name := range names {
		if bits&(1<<i) != 0 {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}
