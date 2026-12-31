package osdmap

import (
	"cmp"
	"encoding/binary"
	"hash/crc32"
	"maps"
	"slices"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// The test encoder writes the layouts that the decoders read. It proves
// decoder behaviour on chosen input. Agreement with Ceph is shown by the
// stock maps in the integration module.

var testFSID = FSID{0: 0xab, 15: 0xcd}

func at(epoch uint32) Identity { return Identity{FSID: testFSID, Epoch: epoch} }

// section wraps a body in a versioned header.
func section(version, compat uint8, body []byte) []byte {
	return (&encoder{}).put(version, compat, uint32(len(body)), body).b
}

func (e *encoder) blob(b []byte) *encoder { return e.put(uint32(len(b)), b) }

func (e *encoder) pg(pg placement.PG) *encoder {
	return e.put(uint8(1), int64(pg.Pool), pg.Seed, int32(-1))
}

// putMap writes a map in the key order of Ceph's ordered containers.
func putMap[K cmp.Ordered, V any](e *encoder, m map[K]V, key func(K), value func(V)) {
	e.put(uint32(len(m)))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		key(k)
		value(m[k])
	}
}

func putPGMap[V any](e *encoder, m map[placement.PG]V, value func(V)) {
	e.put(uint32(len(m)))
	for _, pg := range slices.SortedFunc(maps.Keys(m), func(a, b placement.PG) int {
		return cmp.Or(cmp.Compare(a.Pool, b.Pool), cmp.Compare(a.Seed, b.Seed))
	}) {
		e.pg(pg)
		value(m[pg])
	}
}

func (e *encoder) pgList(pgs []placement.PG) {
	e.put(uint32(len(pgs)))
	for _, pg := range pgs {
		e.pg(pg)
	}
}

func (e *encoder) osds(set []placement.OSD) { e.put(uint32(len(set)), set) }

func (e *encoder) pairs(items []placement.UpmapItem) { e.put(uint32(len(items)), items) }

func (e *encoder) strMap(m map[string]string) {
	str := func(s string) { e.str(s) }
	putMap(e, m, str, str)
}

func (e *encoder) profiles(m map[string]map[string]string) {
	putMap(e, m, func(s string) { e.str(s) }, e.strMap)
}

// rawAddr encodes one address from its socket bytes, family included.
func rawAddr(typ, nonce uint32, sock []byte) []byte {
	body := (&encoder{}).put(typ, nonce).blob(sock).b
	return append([]byte{1}, section(1, 1, body)...)
}

func inet(a, b, c, d byte, port uint16) []byte {
	return []byte{2, 0, byte(port >> 8), byte(port), a, b, c, d, 0, 0, 0, 0, 0, 0, 0, 0}
}

func inet6(ip [16]byte, port uint16, scope uint32) []byte {
	e := (&encoder{}).put(uint16(10), byte(port>>8), byte(port), uint32(0x01020304), ip, scope)
	return e.b
}

func addrList(addrs ...[]byte) []byte {
	e := (&encoder{}).put(uint8(2), uint32(len(addrs)))
	for _, a := range addrs {
		e.put(a)
	}
	return e.b
}

var noAddrs = addrList()

// poolInput holds the pool fields that tests vary.
type poolInput struct {
	version     uint8 // 32 when zero
	typ, size   uint8
	pgs         uint32
	flags       uint64
	snapSeq     uint64
	snaps       map[uint64][]byte
	removed     int    // removed snapshot intervals
	stretch     bool   // carry stretch peering settings
	nonPrimary  []byte // encoded shard bits, two zero words when nil
	shards      []byte // encoded shard mapping and counts of version 33, none when nil
	tail        []byte // data after the last known field
	profile     string
	tierOf      int64 // stored value minus one, so that zero means unset
	badPlaceRef bool  // use a missing CRUSH rule
}

func replicated(pgs uint32) poolInput {
	return poolInput{typ: 1, size: 3, pgs: pgs, flags: uint64(PoolHashPSPool)}
}

func snapRecord(id uint64, sec, nsec uint32, name string) []byte {
	return (&encoder{}).put(id, sec, nsec).str(name).b
}

func (p poolInput) encode() []byte {
	version := p.version
	if version == 0 {
		version = 32
	}
	rule := uint8(1)
	if p.badPlaceRef {
		rule = 77
	}
	var e encoder
	e.put(p.typ, p.size, rule, uint8(2), p.pgs, p.pgs, uint32(0), uint32(0))
	e.put(uint32(5), p.snapSeq, uint32(4))
	putMap(&e, p.snaps, func(id uint64) { e.put(id) }, func(record []byte) {
		e.put(section(2, 2, record))
	})
	e.put(uint32(p.removed), make([]uint64, 2*p.removed))
	e.put(uint64(0), p.flags, uint32(0), uint8(2), uint64(11), uint64(12))
	e.put(uint32(1), uint64(9)) // tiers of this pool
	e.put(p.tierOf-1, uint8(0), int64(21), int64(22))
	e.put(uint32(1)).str("old").str("property")
	e.put(section(1, 1, []byte{0}), uint32(1), uint32(2))
	e.put(uint32(8192))
	e.put([2]uint64{}, [4]uint32{})
	e.str(p.profile)
	if version == 14 {
		return section(version, 5, e.b)
	}
	e.put(uint32(101))
	e.put(uint32(1), uint64(2), uint32(3), uint32(4), uint8(1), uint8(1), uint32(5), uint32(6))
	e.put(section(2, 1, (&encoder{}).put(uint32(0)).b))
	e.put(uint32(102))
	e.put(uint32(1)).str("rbd").strMap(map[string]string{"k": "v"})
	e.put(uint64(0), p.pgs, p.pgs, p.pgs-1, uint32(0), uint32(0), uint32(103), uint8(1))
	e.put(section(1, 1, make([]byte, 61)))
	stretch := []uint32{1, 2, 3, 4}
	switch {
	case version == 30:
		e.put(stretch)
	case version >= 31 && p.stretch:
		e.put(uint8(1), stretch)
	case version >= 31:
		e.put(uint8(0))
	}
	if version >= 32 {
		if p.nonPrimary == nil {
			e.put([2]uint8{})
		}
		e.put(p.nonPrimary)
	}
	if version >= 33 {
		if p.shards == nil {
			e.put(uint32(0), [2]uint8{})
		}
		e.put(p.shards)
	}
	e.put(p.tail)
	return section(version, 5, e.b)
}

// fullInput describes a full map. Zero fields take the values of a small
// healthy cluster from newFull.
type fullInput struct {
	id             Identity
	version        uint8
	osdVersion     uint8
	flags          uint32
	release        uint8
	pools          map[int64][]byte
	names          map[int64]string
	maxOSD         int32
	state, weight  []uint32
	addrs          [][]byte
	affinity       []uint32
	pgTemp         map[placement.PG][]placement.OSD
	primaryTemp    map[placement.PG]placement.OSD
	crush          []byte
	profiles       map[string]map[string]string
	upmap          map[placement.PG][]placement.OSD
	upmapItems     map[placement.PG][]placement.UpmapItem
	upmapPrimaries map[placement.PG]placement.OSD
}

// newFull returns epoch 10 of a cluster with four OSDs and pools 1 and 2.
func newFull() fullInput {
	crush, _ := sampleCRUSH()
	in := fullInput{
		id: at(10), version: 10, osdVersion: 9, release: 20,
		flags:  uint32(FlagSortBitwise),
		pools:  map[int64][]byte{1: replicated(8).encode(), 2: replicated(4).encode()},
		names:  map[int64]string{1: "one", 2: "two"},
		maxOSD: 4,
		crush:  crush,
	}
	for i := range byte(4) {
		in.state = append(in.state, osdExists|osdUp)
		in.weight = append(in.weight, 0x10000)
		in.addrs = append(in.addrs, addrList(rawAddr(2, uint32(i), inet(10, 0, 0, i, 6800))))
	}
	return in
}

func (in fullInput) encode() []byte {
	var e encoder
	e.put(in.id.FSID, in.id.Epoch, [2]uint64{})
	putMap(&e, in.pools, func(id int64) { e.put(id) }, func(p []byte) { e.put(p) })
	putMap(&e, in.names, func(id int64) { e.put(id) }, func(n string) { e.str(n) })
	e.put(int32(9), in.flags, in.maxOSD)
	e.put(uint32(len(in.state)), in.state, uint32(len(in.weight)), in.weight)
	e.put(uint32(len(in.addrs)))
	for _, a := range in.addrs {
		e.put(a)
	}
	putPGMap(&e, in.pgTemp, e.osds)
	putPGMap(&e, in.primaryTemp, func(o placement.OSD) { e.put(o) })
	e.put(uint32(len(in.affinity)), in.affinity)
	e.blob(in.crush)
	e.profiles(in.profiles)
	putPGMap(&e, in.upmap, e.osds)
	putPGMap(&e, in.upmapItems, e.pairs)
	e.put(uint32(3))
	e.put(uint32(1), int64(1), uint32(1), [2]uint64{4, 5}, uint32(0)) // removed snapshots
	e.put([2]uint64{})
	if in.version >= 10 {
		putPGMap(&e, in.upmapPrimaries, func(o placement.OSD) { e.put(o) })
	}

	var o encoder
	o.put(uint32(1), addrList(rawAddr(2, 1, inet(10, 1, 0, 1, 6801))))
	o.put(uint32(1), make([]byte, 25))
	o.put(uint32(1), rawAddr(3, 0, inet(10, 9, 9, 9, 0)), uint64(0))
	o.put(uint32(1), noAddrs)
	o.put(uint32(0)).str("snap")
	o.put(uint32(1), make([]byte, 16))
	o.put(uint32(1), section(4, 1, make([]byte, 40)))
	o.put(uint32(1), noAddrs)
	o.put([3]float32{0.85, 0.95, 0.9}, uint8(12), in.release)
	o.put(uint32(0), uint32(0), uint32(0)) // removed queue, node and class flags
	return seal(in.version, e.b, in.osdVersion, o.b, nil)
}

// seal joins both sections and adds a valid checksum. The tail follows it.
func seal(clientVersion uint8, client []byte, osdVersion uint8, osdData, tail []byte) []byte {
	body := append(section(clientVersion, 1, client), section(osdVersion, 1, osdData)...)
	body = append(append(body, 0, 0, 0, 0), tail...)
	out := section(8, 7, body)
	reseal(out)
	return out
}

// checksumAt returns the position of the checksum, or -1 when the two inner
// section headers do not lead to one.
func checksumAt(data []byte) int {
	pos := sectionHeader
	for range 2 {
		if pos+sectionHeader > len(data) {
			return -1
		}
		n := int(binary.LittleEndian.Uint32(data[pos+2:]))
		if n > len(data)-pos-sectionHeader {
			return -1
		}
		pos += sectionHeader + n
	}
	if pos+4 > len(data) {
		return -1
	}
	return pos
}

// reseal replaces the checksum after a change of the content.
func reseal(data []byte) bool {
	pos := checksumAt(data)
	if pos < 0 {
		return false
	}
	table := crc32.MakeTable(crc32.Castagnoli)
	crc := crc32.Update(0, table, data[:pos])
	crc = crc32.Update(crc, table, data[pos+4:])
	binary.LittleEndian.PutUint32(data[pos:], ^crc)
	return true
}

// incInput describes an incremental. newInc returns one without changes.
type incInput struct {
	id                Identity
	version           uint8
	osdVersion        uint8
	flags             int32
	full, crush       []byte
	maxOSD            int32
	pools             map[int64][]byte
	names             map[int64]string
	oldPools          []int64
	up                map[int32][]byte
	state, weight     map[int32]uint32
	affinity          map[int32]uint32
	pgTemp            map[placement.PG][]placement.OSD
	primaryTemp       map[placement.PG]placement.OSD
	profiles          map[string]map[string]string
	oldProfiles       []string
	upmap             map[placement.PG][]placement.OSD
	oldUpmap          []placement.PG
	upmapItems        map[placement.PG][]placement.UpmapItem
	oldUpmapItems     []placement.PG
	upmapPrimaries    map[placement.PG]placement.OSD
	oldUpmapPrimaries []placement.PG
	release           uint8
}

func newInc(epoch uint32) incInput {
	return incInput{id: at(epoch), version: 9, osdVersion: 9, flags: -1, maxOSD: -1, release: 0xff}
}

func (in incInput) encode() []byte {
	var e encoder
	e.put(in.id.FSID, in.id.Epoch, uint64(0), int64(-1), in.flags)
	e.blob(in.full).blob(in.crush)
	e.put(in.maxOSD)
	poolKey := func(id int64) { e.put(id) }
	osdKey := func(id int32) { e.put(id) }
	word := func(v uint32) { e.put(v) }
	putMap(&e, in.pools, poolKey, func(p []byte) { e.put(p) })
	putMap(&e, in.names, poolKey, func(n string) { e.str(n) })
	e.put(uint32(len(in.oldPools)), in.oldPools)
	putMap(&e, in.up, osdKey, func(a []byte) { e.put(a) })
	putMap(&e, in.state, osdKey, word)
	putMap(&e, in.weight, osdKey, word)
	putPGMap(&e, in.pgTemp, e.osds)
	putPGMap(&e, in.primaryTemp, func(o placement.OSD) { e.put(o) })
	putMap(&e, in.affinity, osdKey, word)
	e.profiles(in.profiles)
	e.put(uint32(len(in.oldProfiles)))
	for _, p := range in.oldProfiles {
		e.str(p)
	}
	putPGMap(&e, in.upmap, e.osds)
	e.pgList(in.oldUpmap)
	putPGMap(&e, in.upmapItems, e.pairs)
	e.pgList(in.oldUpmapItems)
	e.put(uint32(0), uint32(0), [2]uint64{})
	if in.version >= 9 {
		putPGMap(&e, in.upmapPrimaries, func(o placement.OSD) { e.put(o) })
		e.pgList(in.oldUpmapPrimaries)
	}

	var o encoder
	one := []uint32{1, 2} // one entry for osd.2
	o.put(one, noAddrs)
	o.put(one, uint32(5))
	o.put(one, uint32(5), uint32(6))
	o.put(one, uint32(7))
	o.put(uint32(1), rawAddr(3, 0, inet(10, 9, 9, 9, 0)), uint64(0))
	o.put(uint32(1), rawAddr(3, 0, inet(10, 9, 9, 8, 0)))
	o.put(one, noAddrs)
	o.str("")
	o.put(one, make([]byte, 16))
	o.put(one, section(4, 1, make([]byte, 40)))
	o.put(one, noAddrs)
	o.put(uint64(1)<<60, [3]float32{-1, -1, -1}, uint8(0xff), in.release)
	o.put(uint32(0), uint32(0))
	return seal(in.version, e.b, in.osdVersion, o.b, []byte{1, 2, 3, 4})
}

func mustDecode(t testing.TB, in fullInput) *Snapshot {
	t.Helper()
	s, err := Decode(in.encode(), in.id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustApply(t testing.TB, s *Snapshot, in incInput) *Snapshot {
	t.Helper()
	out, err := s.Apply(in.encode(), in.id)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
