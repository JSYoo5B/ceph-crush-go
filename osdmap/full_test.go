package osdmap

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

func TestDecodeFull(t *testing.T) {
	in := newFull()
	pg := placement.PG{Pool: 1, Seed: 3}
	p := replicated(8)
	p.flags |= 1 << 40
	p.snapSeq, p.snaps = 7, map[uint64][]byte{
		3: snapRecord(3, 0, 0, "a"),
		7: snapRecord(7, 0xffffffff, 999_999_999, "b"),
	}
	p.profile = "ec"
	in.pools[1] = p.encode()
	in.flags |= 1 << 30
	in.state[3] = 0
	in.weight[3] = 0x8000
	in.affinity = []uint32{0, 0x8000, 0x10000, 0x10000}
	in.pgTemp = map[placement.PG][]placement.OSD{pg: {2, 1}}
	in.primaryTemp = map[placement.PG]placement.OSD{pg: 1}
	in.profiles = map[string]map[string]string{"ec": {"k": "2", "m": "1"}}
	s := mustDecode(t, in)

	if s.Identity() != in.id || s.Placement().Epoch() != 10 {
		t.Errorf("identity %v, placement epoch %d", s.Identity(), s.Placement().Epoch())
	}
	const recovery, pgLogLimit = 1 << 19, 1 << 22
	if want := Flags(in.flags | recovery | pgLogLimit); s.Flags() != want || s.RequiredRelease() != 20 {
		t.Errorf("flags %#x release %d, want %#x and 20", s.Flags(), s.RequiredRelease(), want)
	}
	if got := s.PoolIDs(); !slices.Equal(got, []placement.PoolID{1, 2}) {
		t.Errorf("pools %v", got)
	}
	got, ok := s.PoolByName("one")
	want := Pool{
		Pool: placement.Pool{
			ID: 1, Type: placement.Replicated, Size: 3, Rule: 1, PGNum: 8, PGPNum: 8,
			ObjectHash: placement.HashRJenkins, HashPSPool: true,
		},
		Name: "one", Flags: PoolHashPSPool | PoolPoolSnaps | 1<<40, MinSize: 2,
		PGNumPending: 7, StripeWidth: 8192, ErasureCodeProfile: "ec",
		TierOf: NoPool, ReadTier: 21, WriteTier: 22,
		LastForceResend: 103, LastForceResendPreNautilus: 102, LastForceResendPreLuminous: 101,
		SnapSeq: 7, Snaps: []PoolSnap{
			{ID: 3, Name: "a", CreatedAt: time.Unix(0, 0).UTC()},
			{ID: 7, Name: "b", CreatedAt: time.Unix(0xffffffff, 999_999_999).UTC()},
		},
	}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("pool\n got %+v\nwant %+v", got, want)
	}
	if prof, ok := s.ErasureCodeProfile("ec"); !ok || prof["k"] != "2" || prof["m"] != "1" {
		t.Errorf("profile %v", prof)
	}
	if s.MaxOSD() != 4 {
		t.Errorf("max OSD %d", s.MaxOSD())
	}
	o, ok := s.OSD(1)
	wantOSD := OSD{
		OSDState:  placement.OSDState{Exists: true, Up: true, Weight: 0x10000, PrimaryAffinity: 0x8000},
		StateBits: osdExists | osdUp,
		Addrs:     []Addr{{Type: AddrMsgr2, Nonce: 1, AddrPort: netip.MustParseAddrPort("10.0.0.1:6800")}},
	}
	if !ok || !reflect.DeepEqual(o, wantOSD) {
		t.Errorf("OSD\n got %+v\nwant %+v", o, wantOSD)
	}
	if o, _ := s.OSD(3); o.Exists || o.Weight != 0x8000 {
		t.Errorf("removed OSD %+v", o)
	}
	m, err := s.Placement().Map(pg)
	if err != nil || !slices.Equal(m.Acting, []placement.OSD{2, 1}) || m.ActingPrimary != 1 {
		t.Errorf("mapping %+v, %v", m, err)
	}

	for _, id := range []placement.OSD{-1, 4, placement.NoOSD} {
		if _, ok := s.OSD(id); ok {
			t.Errorf("osd.%d is within the map", id)
		}
	}
	if _, ok := s.Pool(9); ok {
		t.Error("pool 9 exists")
	}
	if _, ok := s.PoolByName("none"); ok {
		t.Error("pool none exists")
	}
	if _, ok := s.ErasureCodeProfile("none"); ok {
		t.Error("profile none exists")
	}
}

// Ceph indexes names in the order of pool IDs, so the last pool wins. The
// answer must at least not vary between calls.
func TestDuplicatePoolNames(t *testing.T) {
	in := newFull()
	in.names = map[int64]string{1: "same", 2: "same"}
	s := mustDecode(t, in)
	for range 100 {
		if p, ok := s.PoolByName("same"); !ok || p.ID != 2 {
			t.Fatalf("got pool %d, want 2", p.ID)
		}
	}
}

func TestIdentityString(t *testing.T) {
	const want = "ab000000-0000-0000-0000-0000000000cd epoch 7"
	if got := at(7).String(); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// Version 9 omits the primary upmaps instead of encoding an empty table.
func TestDecodeOldestVersions(t *testing.T) {
	in := newFull()
	in.version = 9
	s := mustDecode(t, in)
	inc := newInc(11)
	inc.version = 8
	inc.weight = map[int32]uint32{0: 5}
	if o, _ := mustApply(t, s, inc).OSD(0); o.Weight != 5 {
		t.Errorf("weight %d, want 5", o.Weight)
	}
}

func TestInspect(t *testing.T) {
	for name, data := range map[string][]byte{"full": newFull().encode(), "incremental": newInc(10).encode()} {
		if id, err := Inspect(data); err != nil || id != at(10) {
			t.Errorf("%s: %v, %v", name, id, err)
		}
		data[len(data)/2] ^= 1
		if id, err := Inspect(data); !errors.Is(err, ErrCorrupt) || id != (Identity{}) {
			t.Errorf("damaged %s: %v, %v", name, id, err)
		}
	}
	short := seal(10, []byte{1, 2}, 9, nil, nil)
	if _, err := Inspect(short); !errors.Is(err, ErrCorrupt) {
		t.Errorf("missing identity: %v", err)
	}
}

// decoders runs a check against both encodings.
func decoders(t *testing.T, check func(t *testing.T, data []byte, decode func([]byte) (*Snapshot, error))) {
	base := mustDecode(t, newFull())
	inc := newInc(11)
	inc.weight = map[int32]uint32{1: 7}
	inc.pools = map[int64][]byte{3: replicated(2).encode()}
	t.Run("full", func(t *testing.T) {
		check(t, newFull().encode(), func(b []byte) (*Snapshot, error) { return Decode(b, at(10)) })
	})
	t.Run("incremental", func(t *testing.T) {
		check(t, inc.encode(), func(b []byte) (*Snapshot, error) { return base.Apply(b, at(11)) })
	})
}

func TestTruncated(t *testing.T) {
	decoders(t, func(t *testing.T, data []byte, decode func([]byte) (*Snapshot, error)) {
		for n := range data {
			if s, err := decode(data[:n]); s != nil || !errors.Is(err, ErrCorrupt) {
				t.Fatalf("cut at byte %d of %d: %v", n, len(data), err)
			}
		}
		if s, err := decode(append(slices.Clone(data), 0)); s != nil || !errors.Is(err, ErrCorrupt) {
			t.Errorf("trailing byte: %v", err)
		}
	})
}

func TestBitFlips(t *testing.T) {
	decoders(t, func(t *testing.T, data []byte, decode func([]byte) (*Snapshot, error)) {
		for i := range data {
			for bit := range 8 {
				data[i] ^= 1 << bit
				s, err := decode(data)
				data[i] ^= 1 << bit
				switch {
				case s != nil || err == nil:
					t.Fatalf("byte %d bit %d: accepted", i, bit)
				case errors.Is(err, ErrCorrupt):
				case i < 2 && errors.Is(err, crush.ErrUnsupported):
					// The version decides how to find the checksum.
				default:
					t.Fatalf("byte %d bit %d: %v", i, bit, err)
				}
			}
		}
	})
}

// With valid checksums, a cut inside either section still has to be found.
func TestTruncatedContent(t *testing.T) {
	decoders(t, func(t *testing.T, data []byte, decode func([]byte) (*Snapshot, error)) {
		client := data[2*sectionHeader:]
		n := int(binary.LittleEndian.Uint32(data[sectionHeader+2:]))
		client = client[:n]
		osdStart := 2*sectionHeader + n
		osdData := data[osdStart+sectionHeader : checksumAt(data)]
		tail := data[checksumAt(data)+4:]
		for cut := range client {
			s, err := decode(seal(data[sectionHeader], client[:cut], data[osdStart], osdData, tail))
			if s != nil || !errors.Is(err, ErrCorrupt) {
				t.Fatalf("client data cut at byte %d of %d: %v", cut, n, err)
			}
		}
		// Fields after the required release are not read.
		read := len(osdData) - 12
		if len(tail) > 0 {
			read = len(osdData) - 8
		}
		for cut := range read {
			s, err := decode(seal(data[sectionHeader], client, data[osdStart], osdData[:cut], tail))
			if s != nil || !errors.Is(err, ErrCorrupt) {
				t.Fatalf("OSD data cut at byte %d of %d: %v", cut, len(osdData), err)
			}
		}
	})
}

func TestDecodeRefusals(t *testing.T) {
	envelopeVersion := func(version, compat uint8) []byte {
		data := newFull().encode()
		data[0], data[1] = version, compat
		reseal(data)
		return data
	}
	client := func(version, compat uint8) []byte {
		data := newFull().encode()
		data[6], data[7] = version, compat
		reseal(data)
		return data
	}
	with := func(change func(*fullInput)) []byte {
		in := newFull()
		change(&in)
		return in.encode()
	}
	for name, c := range map[string]struct {
		data []byte
		want error
	}{
		"nil":                {nil, ErrCorrupt},
		"other cluster":      {with(func(in *fullInput) { in.id.FSID[0]++ }), ErrWrongMap},
		"other epoch":        {with(func(in *fullInput) { in.id.Epoch++ }), ErrWrongMap},
		"envelope 7":         {envelopeVersion(7, 7), crush.ErrUnsupported},
		"envelope compat":    {envelopeVersion(9, 9), crush.ErrUnsupported},
		"old client data":    {client(8, 1), crush.ErrUnsupported},
		"future client data": {client(11, 11), crush.ErrUnsupported},
		"old OSD data":       {with(func(in *fullInput) { in.osdVersion = 8 }), crush.ErrUnsupported},
		"too many OSDs":      {with(func(in *fullInput) { in.maxOSD = OSDLimit + 1 }), crush.ErrUnsupported},
		"max_osd mismatch":   {with(func(in *fullInput) { in.maxOSD = 5 }), ErrCorrupt},
		"weight count":       {with(func(in *fullInput) { in.weight = in.weight[:3] }), ErrCorrupt},
		"address count":      {with(func(in *fullInput) { in.addrs = in.addrs[:3] }), ErrCorrupt},
		"affinity count":     {with(func(in *fullInput) { in.affinity = []uint32{1} }), ErrCorrupt},
		"CRUSH map":          {with(func(in *fullInput) { in.crush = in.crush[:20] }), ErrCorrupt},
		"missing rule":       {with(func(in *fullInput) { in.pools[1] = poolInput{typ: 1, size: 3, pgs: 8, badPlaceRef: true}.encode() }), crush.ErrInvalidInput},
		"pool type":          {with(func(in *fullInput) { in.pools[1] = poolInput{typ: 2, size: 3, pgs: 8}.encode() }), crush.ErrUnsupported},
		"old pool":           {with(func(in *fullInput) { p := replicated(8); p.version = 28; in.pools[1] = p.encode() }), crush.ErrUnsupported},
		// Version 2 has no compatible version and length after its version.
		"unframed pool": {with(func(in *fullInput) { in.pools[1] = append([]byte{2, 1, 3, 0, 2}, make([]byte, 60)...) }), crush.ErrUnsupported},
		"oversized shard bits": {with(func(in *fullInput) {
			p := replicated(8)
			p.nonPrimary = slices.Repeat([]byte{0xff}, 20)
			in.pools[1] = p.encode()
		}), ErrCorrupt},
		"shard bits past 64": {with(func(in *fullInput) {
			p := replicated(8)
			p.nonPrimary = append(slices.Repeat([]byte{0xff}, 9), 2, 0)
			in.pools[1] = p.encode()
		}), ErrCorrupt},
		"shards without EC opt": {with(func(in *fullInput) { p := replicated(8); p.nonPrimary = []byte{2, 0}; in.pools[1] = p.encode() }), crush.ErrInvalidInput},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := Decode(c.data, at(10))
			if s != nil || !errors.Is(err, c.want) {
				t.Errorf("got %v, want %v", err, c.want)
			}
			if err != nil && err.Error() == "" {
				t.Error("empty message")
			}
		})
	}
}

// A later compatible version keeps the old layout and appends fields.
func TestDecodeCompatibleNewerVersions(t *testing.T) {
	in := newFull()
	in.version, in.osdVersion = 11, 13
	p := replicated(8)
	p.version, p.tail = 34, []byte{1, 2, 3}
	in.pools[1] = p.encode()
	s := mustDecode(t, in)
	if got, ok := s.Pool(1); !ok || got.PGNum != 8 {
		t.Errorf("pool %+v", got)
	}
}

func TestPoolVersions(t *testing.T) {
	for _, version := range []uint8{29, 30, 31, 32, 33} {
		for _, stretch := range []bool{false, true} {
			in := newFull()
			p := replicated(8)
			p.version, p.stretch, p.tierOf = version, stretch, 6
			in.pools[1] = p.encode()
			got, _ := mustDecode(t, in).Pool(1)
			if got.TierOf != 5 || got.LastForceResend != 103 || len(got.NonPrimaryShards) != 0 {
				t.Errorf("version %d stretch %v: %+v", version, stretch, got)
			}
		}
	}
}

func TestClientPool(t *testing.T) {
	in := newFull()
	p := poolInput{version: 14, typ: 3, size: 3, pgs: 8, flags: uint64(PoolHashPSPool), profile: "ec21"}
	in.pools[1] = p.encode()
	s := mustDecode(t, in)
	got, _ := s.Pool(1)
	if !got.MissingMergeAndResend || !got.HashPSPool || got.MinSize != 2 || got.StripeWidth != 8192 || got.ErasureCodeProfile != "ec21" ||
		got.PGNumPending != 8 || got.LastForceResend != 0 || got.LastForceResendPreNautilus != 0 || got.LastForceResendPreLuminous != 0 {
		t.Fatalf("client pool: %+v", got)
	}

	// An update can arrive over a different session. Keep the indication
	// on the individual pool and replace it with the new pool record.
	update := newInc(11)
	update.pools = map[int64][]byte{1: replicated(8).encode(), 2: in.pools[1]}
	next, err := s.Apply(update.encode(), update.id)
	if err != nil {
		t.Fatal(err)
	}
	modern, _ := next.Pool(1)
	client, _ := next.Pool(2)
	if modern.MissingMergeAndResend || modern.LastForceResend != 103 || modern.PGNumPending != 7 ||
		!client.MissingMergeAndResend || client.LastForceResend != 0 || client.PGNumPending != 8 {
		t.Errorf("updated pools: %+v, %+v", modern, client)
	}
}

func TestClientPoolRefusals(t *testing.T) {
	base := mustDecode(t, newFull())
	p := poolInput{version: 14, typ: 3, size: 3, pgs: 8, profile: "ec21"}
	raw := p.encode()
	p.flags = uint64(PoolECOptimizations)
	for name, tc := range map[string]struct {
		data []byte
		want error
	}{
		"optimized EC":      {p.encode(), crush.ErrUnsupported},
		"truncated profile": {section(14, 5, raw[sectionHeader:len(raw)-1]), ErrCorrupt},
		"earlier pool":      {section(13, 5, raw[sectionHeader:]), crush.ErrUnsupported},
		"later pool":        {section(15, 5, raw[sectionHeader:]), crush.ErrUnsupported},
	} {
		full, update := newFull(), newInc(11)
		full.pools[1] = tc.data
		update.pools = map[int64][]byte{1: tc.data}
		if got, err := Decode(full.encode(), full.id); got != nil || !errors.Is(err, tc.want) {
			t.Errorf("%s: Decode got %v, %v", name, got, err)
		}
		if got, err := base.Apply(update.encode(), update.id); got != nil || !errors.Is(err, tc.want) {
			t.Errorf("%s: Apply got %v, %v", name, got, err)
		}
	}
}

func TestNonPrimaryShards(t *testing.T) {
	in := newFull()
	p := poolInput{typ: 3, size: 70, pgs: 8, flags: uint64(PoolECOptimizations)}
	// Shards 1, 8 and 63 in the first word and 64 in the second.
	p.nonPrimary = append(binary.AppendUvarint(nil, 1<<1|1<<8|1<<63), 1)
	in.pools[1] = p.encode()
	got, _ := mustDecode(t, in).Pool(1)
	if want := []placement.Shard{1, 8, 63, 64}; !slices.Equal(got.NonPrimaryShards, want) || !got.ECOptimizations {
		t.Errorf("shards %v, want %v", got.NonPrimaryShards, want)
	}
}

func TestShardMapping(t *testing.T) {
	ec := func(version uint8, shards []byte) Pool {
		in := newFull()
		p := poolInput{version: version, typ: 3, size: 3, pgs: 8, shards: shards}
		in.pools[1] = p.encode()
		got, _ := mustDecode(t, in).Pool(1)
		return got
	}
	got := ec(33, []byte{3, 0, 0, 0, 1, 2, 0, 1, 2, 1, 1})
	if want := []placement.Shard{1, 2, 0}; !slices.Equal(got.ShardMapping, want) {
		t.Errorf("mapping %v, want %v", got.ShardMapping, want)
	}
	if got.DataShards != (ShardCount{2, true}) || got.CodingShards != (ShardCount{1, true}) {
		t.Errorf("counts %v and %v", got.DataShards, got.CodingShards)
	}
	// An absent count differs from a stored zero.
	got = ec(33, []byte{0, 0, 0, 0, 0, 1, 0})
	if got.ShardMapping != nil || got.DataShards.Stored || got.CodingShards != (ShardCount{0, true}) {
		t.Errorf("mapping %v, counts %v and %v", got.ShardMapping, got.DataShards, got.CodingShards)
	}
	got = ec(32, nil)
	if got.ShardMapping != nil || got.DataShards.Stored || got.CodingShards.Stored {
		t.Errorf("version 32: mapping %v, counts %v and %v", got.ShardMapping, got.DataShards, got.CodingShards)
	}
}

// Pools from before the snapshot mode was recorded have neither flag.
func TestSnapshotMode(t *testing.T) {
	for name, c := range map[string]struct {
		seq     uint64
		flags   PoolFlags
		removed int
		want    PoolFlags
	}{
		"no snapshots":  {0, 0, 1, 0},
		"pool":          {4, 0, 0, PoolPoolSnaps},
		"self-managed":  {4, 0, 2, PoolSelfManagedSnap},
		"stored choice": {4, PoolPoolSnaps, 2, PoolPoolSnaps},
	} {
		in := newFull()
		p := poolInput{typ: 1, size: 3, pgs: 8, snapSeq: c.seq, flags: uint64(c.flags), removed: c.removed}
		in.pools[1] = p.encode()
		if got, _ := mustDecode(t, in).Pool(1); got.Flags != c.want {
			t.Errorf("%s: flags %#x, want %#x", name, got.Flags, c.want)
		}
	}
}

func TestAddresses(t *testing.T) {
	ip6 := netip.MustParseAddr("fe80::1").As16()
	in := newFull()
	in.addrs[0] = addrList(
		rawAddr(2, 7, inet(192, 0, 2, 1, 6802)),
		rawAddr(1, 7, inet(192, 0, 2, 1, 6803)),
	)
	in.addrs[1] = addrList(rawAddr(2, 8, inet6(ip6, 6804, 0)), rawAddr(2, 9, inet6(ip6, 6805, 3)))
	in.addrs[2] = addrList(rawAddr(0, 1, nil), rawAddr(0, 2, make([]byte, 28)))
	in.addrs[3] = noAddrs
	s := mustDecode(t, in)
	for id, want := range [][]Addr{
		{
			{AddrMsgr2, 7, netip.MustParseAddrPort("192.0.2.1:6802")},
			{AddrLegacy, 7, netip.MustParseAddrPort("192.0.2.1:6803")},
		},
		{
			{AddrMsgr2, 8, netip.MustParseAddrPort("[fe80::1]:6804")},
			{AddrMsgr2, 9, netip.MustParseAddrPort("[fe80::1%3]:6805")},
		},
		{{AddrNone, 1, netip.AddrPort{}}, {AddrNone, 2, netip.AddrPort{}}},
		nil,
	} {
		if o, _ := s.OSD(placement.OSD(id)); !slices.Equal(o.Addrs, want) {
			t.Errorf("osd.%d: %v, want %v", id, o.Addrs, want)
		}
	}
}

func TestAddressRefusals(t *testing.T) {
	marked := func(b []byte, marker byte) []byte {
		b = slices.Clone(b)
		b[0] = marker
		return b
	}
	good := rawAddr(2, 0, inet(10, 0, 0, 1, 1))
	for name, c := range map[string]struct {
		addrs []byte
		want  error
	}{
		"legacy list":    {marked(noAddrs, 0), crush.ErrUnsupported},
		"single address": {marked(noAddrs, 1), crush.ErrUnsupported},
		"future list":    {marked(noAddrs, 3), crush.ErrUnsupported},
		"legacy address": {addrList(marked(good, 0)), crush.ErrUnsupported},
		"family":         {addrList(rawAddr(2, 0, []byte{1, 0, 0, 0})), crush.ErrUnsupported},
		"half a family":  {addrList(rawAddr(2, 0, []byte{2})), ErrCorrupt},
		"short IPv4":     {addrList(rawAddr(2, 0, inet(1, 2, 3, 4, 5)[:6])), ErrCorrupt},
		"short IPv6":     {addrList(rawAddr(2, 0, inet6([16]byte{}, 5, 0)[:20])), ErrCorrupt},
	} {
		in := newFull()
		in.addrs[1] = c.addrs
		if s, err := Decode(in.encode(), in.id); s != nil || !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
	}
}

// Counts larger than the input must be refused before allocating for them.
func TestHugeCounts(t *testing.T) {
	decoders(t, func(t *testing.T, data []byte, decode func([]byte) (*Snapshot, error)) {
		var before, after runtime.MemStats
		end := checksumAt(data)
		// Every aligned or unaligned word may be a count.
		for i := 2 * sectionHeader; i+4 <= end; i++ {
			damaged := slices.Clone(data)
			binary.LittleEndian.PutUint32(damaged[i:], 0x7fffffff)
			if !reseal(damaged) {
				continue
			}
			runtime.ReadMemStats(&before)
			_, _ = decode(damaged)
			runtime.ReadMemStats(&after)
			if n := after.TotalAlloc - before.TotalAlloc; n > 1<<20 {
				t.Fatalf("count at byte %d: %d bytes allocated for %d bytes of input", i, n, len(data))
			}
		}
	})
}

func TestInputIsNotRetained(t *testing.T) {
	in := newFull()
	in.profiles = map[string]map[string]string{"ec": {"k": "2"}}
	in.pgTemp = map[placement.PG][]placement.OSD{{Pool: 1}: {2, 1}}
	data := in.encode()
	s, err := Decode(data, in.id)
	if err != nil {
		t.Fatal(err)
	}
	inc := newInc(11)
	inc.names = map[int64]string{1: "renamed"}
	inc.up = map[int32][]byte{0: addrList(rawAddr(2, 1, inet(10, 0, 0, 9, 1)))}
	update := inc.encode()
	next, err := s.Apply(update, inc.id)
	if err != nil {
		t.Fatal(err)
	}
	for i := range data {
		data[i] = 0xff
	}
	for i := range update {
		update[i] = 0xff
	}
	if want := mustDecode(t, in); !reflect.DeepEqual(s, want) {
		t.Error("full snapshot changed with its input")
	}
	if want := mustApply(t, mustDecode(t, in), inc); !reflect.DeepEqual(next, want) {
		t.Error("updated snapshot changed with its input")
	}
}

func TestResultsAreCopies(t *testing.T) {
	in := newFull()
	in.profiles = map[string]map[string]string{"ec": {"k": "2"}}
	p := poolInput{typ: 3, size: 4, pgs: 8, flags: uint64(PoolECOptimizations), nonPrimary: []byte{2, 0},
		version: 33, shards: []byte{1, 0, 0, 0, 0, 0, 0},
		snapSeq: 1, snaps: map[uint64][]byte{1: snapRecord(1, 0, 0, "s")}}
	in.pools[1] = p.encode()
	s := mustDecode(t, in)
	pool, _ := s.Pool(1)
	pool.NonPrimaryShards[0], pool.ShardMapping[0], pool.Snaps[0].Name = 3, 3, "changed"
	o, _ := s.OSD(0)
	o.Addrs[0].Nonce = 99
	prof, _ := s.ErasureCodeProfile("ec")
	prof["k"] = "9"
	s.PoolIDs()[0] = 77
	if !reflect.DeepEqual(s, mustDecode(t, in)) {
		t.Error("snapshot changed through a returned value")
	}
}
