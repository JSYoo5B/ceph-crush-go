package osdmap

import (
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// benchSize describes a root of straw2 hosts and three replicated pools of
// size 3. Every OSD has a msgr2 and a legacy address.
type benchSize struct {
	name           string
	hosts, perHost int
	pgs            uint32 // of each pool
}

// small has 32 OSDs and 384 PGs. large has 4000 OSDs and 12288 PGs.
var benchSizes = []benchSize{
	{"small", 8, 4, 128},
	{"large", 200, 20, 4096},
}

const benchPools = 3

func (z benchSize) osds() int { return z.hosts * z.perHost }

// crushMap encodes the hierarchy. The weight of osd.0 distinguishes maps.
func (z benchSize) crushMap(firstWeight uint32) []byte {
	var e encoder
	bucket := func(index int, typ uint16, items []int32, weights []uint32) {
		e.put(uint32(crush.Straw2), int32(-1-index), typ, uint8(crush.Straw2), uint8(0), uint32(0), uint32(len(items)), items, weights)
	}
	e.put(uint32(crushMagic), int32(z.hosts+1), uint32(2), int32(z.osds()))
	var hosts []int32
	var hostWeights []uint32
	for h := range z.hosts {
		var items []int32
		var weights []uint32
		for i := range z.perHost {
			items = append(items, int32(h*z.perHost+i))
			weights = append(weights, 0x10000)
		}
		if h == 0 {
			weights[0] = firstWeight
		}
		bucket(h, 1, items, weights)
		hosts = append(hosts, int32(-1-h))
		hostWeights = append(hostWeights, uint32(z.perHost)*0x10000)
	}
	bucket(z.hosts, 2, hosts, hostWeights)
	e.put(uint32(0), uint32(1), uint32(3), uint8(1), uint8(crush.Replicated), uint8(1), uint8(10))
	e.put([]int32{int32(crush.OpTake), int32(-1 - z.hosts), 0, int32(crush.OpChooseLeafFirstN), 0, 1, int32(crush.OpEmit), 0, 0})
	e.put(uint32(0), uint32(0), uint32(0)) // names
	e.put(uint32(0), uint32(0), uint32(50), uint32(1), uint8(1), uint8(1), uint32(0x36), uint8(1))
	e.put(uint32(0), uint32(0), uint32(0), uint32(0)) // classes and choose_args
	e.put(uint32(100), uint32(100))
	return e.b
}

// set returns three OSDs on consecutive hosts.
func (z benchSize) set(seed uint32) []placement.OSD {
	out := make([]placement.OSD, 3)
	for i := range out {
		out[i] = placement.OSD((int(seed) + i) % z.hosts * z.perHost)
	}
	return out
}

// full encodes epoch 10. Of the PGs, one in 16 has a full upmap, one in four
// an upmap item and one in 32 temporary sets. One OSD in eight has reduced
// primary affinity.
func (z benchSize) full() fullInput {
	in := fullInput{
		id: at(10), version: 10, osdVersion: 9, release: 20, flags: uint32(FlagSortBitwise),
		pools: map[int64][]byte{}, names: map[int64]string{},
		maxOSD: int32(z.osds()), crush: z.crushMap(0x10000),
		upmap:       map[placement.PG][]placement.OSD{},
		upmapItems:  map[placement.PG][]placement.UpmapItem{},
		pgTemp:      map[placement.PG][]placement.OSD{},
		primaryTemp: map[placement.PG]placement.OSD{},
	}
	for i := range z.osds() {
		affinity := uint32(defaultAffinity)
		if i%8 == 0 {
			affinity = 0x8000
		}
		in.state = append(in.state, osdExists|osdUp)
		in.weight = append(in.weight, 0x10000)
		in.affinity = append(in.affinity, affinity)
		in.addrs = append(in.addrs, benchAddrs(i, 1))
	}
	for id := range int64(benchPools) {
		id++
		in.pools[id], in.names[id] = replicated(z.pgs).encode(), fmt.Sprintf("pool-%d", id)
		for seed := range z.pgs {
			pg, set := placement.PG{Pool: placement.PoolID(id), Seed: seed}, z.set(seed)
			if seed%16 == 1 {
				in.upmap[pg] = set
			}
			if seed%4 == 2 {
				in.upmapItems[pg] = []placement.UpmapItem{{From: set[0], To: set[0] + 1}}
			}
			if seed%32 == 3 {
				in.pgTemp[pg] = set
				in.primaryTemp[pg] = set[1]
			}
		}
	}
	return in
}

func benchAddrs(osd int, nonce uint32) []byte {
	hi, lo := byte(osd>>8), byte(osd)
	return addrList(rawAddr(2, nonce, inet(10, 0, hi, lo, 6800)), rawAddr(1, nonce, inet(10, 0, hi, lo, 6801)))
}

// benchUpdates lists incrementals that each contain one kind of change. The
// step varies the affected OSD or PG.
var benchUpdates = []struct {
	name   string
	change func(in *incInput, z benchSize, step uint32)
}{
	{"empty", func(*incInput, benchSize, uint32) {}},
	{"osd_down", func(in *incInput, z benchSize, step uint32) {
		in.state = map[int32]uint32{int32(step) % int32(z.osds()): osdUp}
	}},
	{"osd_up", func(in *incInput, z benchSize, step uint32) {
		osd := int32(step) % int32(z.osds())
		in.up = map[int32][]byte{osd: benchAddrs(int(osd), step+2)}
	}},
	{"pg_temp", func(in *incInput, z benchSize, step uint32) {
		in.pgTemp = map[placement.PG][]placement.OSD{}
		in.primaryTemp = map[placement.PG]placement.OSD{}
		for i := range uint32(8) {
			pg := placement.PG{Pool: 1, Seed: (step*8 + i) % z.pgs}
			in.pgTemp[pg], in.primaryTemp[pg] = z.set(step+i), -1
		}
	}},
	{"upmap", func(in *incInput, z benchSize, step uint32) {
		set := z.set(step)
		in.upmapItems = map[placement.PG][]placement.UpmapItem{{Pool: 1, Seed: step % z.pgs}: {{From: set[0], To: set[0] + 1}}}
	}},
	{"pool", func(in *incInput, z benchSize, step uint32) {
		p := replicated(z.pgs)
		p.snapSeq = uint64(step) + 1
		in.pools = map[int64][]byte{1: p.encode()}
	}},
	{"crush", func(in *incInput, z benchSize, step uint32) { in.crush = z.crushMap(0x8000 + step) }},
}

// benchEpochs encodes consecutive updates from epoch 11 that rotate through
// the kinds of small changes: an OSD going down and up and PG overrides.
func benchEpochs(z benchSize, n int) []incInput {
	out := make([]incInput, n)
	for i := range out {
		out[i] = newInc(uint32(11 + i))
		// 1 to 4 are the small changes. An OSD comes back in the next epoch.
		kind := 1 + i%4
		benchUpdates[kind].change(&out[i], z, uint32(i-i%4))
	}
	return out
}

type encodedMap struct {
	id   Identity
	data []byte
}

func encodeAll(in []incInput) []encodedMap {
	out := make([]encodedMap, len(in))
	for i, u := range in {
		out[i] = encodedMap{u.id, u.encode()}
	}
	return out
}

func eachSize(b *testing.B, f func(*testing.B, benchSize)) {
	for _, z := range benchSizes {
		b.Run(z.name, func(b *testing.B) { f(b, z) })
	}
}

func BenchmarkDecodeCRUSH(b *testing.B) {
	eachSize(b, func(b *testing.B, z benchSize) {
		data := z.crushMap(0x10000)
		b.SetBytes(int64(len(data)))
		b.ReportAllocs()
		for b.Loop() {
			if _, err := DecodeCRUSH(data); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkDecode(b *testing.B) {
	eachSize(b, func(b *testing.B, z benchSize) {
		in := z.full()
		data := in.encode()
		b.SetBytes(int64(len(data)))
		b.ReportAllocs()
		for b.Loop() {
			if _, err := Decode(data, in.id); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkApply applies one update of each kind to the full map.
func BenchmarkApply(b *testing.B) {
	eachSize(b, func(b *testing.B, z benchSize) {
		s := mustDecode(b, z.full())
		for _, u := range benchUpdates {
			b.Run(u.name, func(b *testing.B) {
				in := newInc(11)
				u.change(&in, z, 5)
				data := in.encode()
				b.ReportAllocs()
				for b.Loop() {
					if _, err := s.Apply(data, in.id); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "updates/s")
			})
		}
	})
}

// BenchmarkApplySequence follows 64 epochs of small changes and drops each
// old snapshot. The gcs/op metric counts collections during one sequence.
func BenchmarkApplySequence(b *testing.B) {
	eachSize(b, func(b *testing.B, z benchSize) {
		const epochs = 64
		first := mustDecode(b, z.full())
		updates := encodeAll(benchEpochs(z, epochs))
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		b.ReportAllocs()
		for b.Loop() {
			s := first
			for _, u := range updates {
				var err error
				if s, err = s.Apply(u.data, u.id); err != nil {
					b.Fatal(err)
				}
			}
		}
		runtime.ReadMemStats(&after)
		b.ReportMetric(epochs*float64(b.N)/b.Elapsed().Seconds(), "updates/s")
		b.ReportMetric(float64(after.NumGC-before.NumGC)/float64(b.N), "gcs/op")
	})
}

// BenchmarkLookupDuringUpdates maps PGs from GOMAXPROCS goroutines while one
// more applies updates without pause and publishes each snapshot.
func BenchmarkLookupDuringUpdates(b *testing.B) {
	eachSize(b, func(b *testing.B, z benchSize) {
		first := mustDecode(b, z.full())
		updates := encodeAll(benchEpochs(z, 64))
		var current atomic.Pointer[Snapshot]
		current.Store(first)
		stop, done := make(chan struct{}), make(chan int)
		go func() {
			applied, s := 0, first
			defer func() { done <- applied }()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if applied%len(updates) == 0 {
					s = first
				}
				u := updates[applied%len(updates)]
				next, err := s.Apply(u.data, u.id)
				if err != nil {
					b.Error(err)
					return
				}
				s = next
				current.Store(s)
				applied++
			}
		}()
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for seed := uint32(0); pb.Next(); seed++ {
				if _, err := current.Load().Placement().Map(placement.PG{Pool: 1, Seed: seed % z.pgs}); err != nil {
					b.Error(err)
					return
				}
			}
		})
		elapsed := b.Elapsed().Seconds()
		close(stop)
		b.ReportMetric(float64(b.N)/elapsed, "lookups/s")
		b.ReportMetric(float64(<-done)/elapsed, "updates/s")
	})
}

// liveHeap returns the bytes of reachable objects.
func liveHeap() int64 {
	runtime.GC()
	runtime.GC() // also frees what finalizers and pools held in the first cycle
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// BenchmarkRetained measures reachable heap, not time. The metrics are:
//
//	input-B          encoded full map, held only while the caller keeps it
//	decoded-B        decoded state of one snapshot without its placement data
//	snapshot-B       one complete snapshot
//	next-snapshot-B  each further snapshot when 64 more are kept
//	unreclaimed-B    growth over one snapshot after all but the last are released
//
// Compare B/op of BenchmarkDecode and BenchmarkApply for what a call
// allocates in total, including data it discards.
func BenchmarkRetained(b *testing.B) {
	eachSize(b, func(b *testing.B, z benchSize) {
		const epochs = 64
		in := z.full()
		updates := encodeAll(benchEpochs(z, epochs))
		var input, decoded, snapshot, next, unreclaimed int64
		for b.Loop() {
			start := liveHeap()
			data := in.encode()
			withInput := liveHeap()
			s, err := Decode(data, in.id)
			if err != nil {
				b.Fatal(err)
			}
			input += withInput - start
			runtime.KeepAlive(data)
			data = nil
			one := liveHeap() - start
			snapshot += one
			st := s.st
			s = nil
			decoded += liveHeap() - start
			if s, err = newSnapshot(st); err != nil {
				b.Fatal(err)
			}
			st = state{}

			kept := []*Snapshot{s}
			for _, u := range updates {
				if s, err = s.Apply(u.data, u.id); err != nil {
					b.Fatal(err)
				}
				kept = append(kept, s)
			}
			next += (liveHeap() - start - one) / epochs
			runtime.KeepAlive(kept)
			kept = nil
			unreclaimed += liveHeap() - start - one
			runtime.KeepAlive(s)
		}
		b.ReportMetric(0, "ns/op")
		for unit, total := range map[string]int64{"input-B": input, "decoded-B": decoded, "snapshot-B": snapshot,
			"next-snapshot-B": next, "unreclaimed-B": unreclaimed} {
			b.ReportMetric(float64(total)/float64(b.N), unit)
		}
	})
}
