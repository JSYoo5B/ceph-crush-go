package osdmap

import (
	"slices"
	"time"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// PoolFlags holds the flag bits of a pool as stored in the map. Bits without
// a constant here remain set.
type PoolFlags uint64

// Pool flags that affect placement or how a client addresses a request. The
// names follow the flag names in stock dumps.
const (
	PoolHashPSPool      PoolFlags = 1 << 0
	PoolFull            PoolFlags = 1 << 1
	PoolECOverwrites    PoolFlags = 1 << 2
	PoolFullQuota       PoolFlags = 1 << 10
	PoolSelfManagedSnap PoolFlags = 1 << 13
	PoolPoolSnaps       PoolFlags = 1 << 14
	PoolCreating        PoolFlags = 1 << 15
	PoolEIO             PoolFlags = 1 << 16
	PoolECOptimizations PoolFlags = 1 << 19
	PoolSplitReads      PoolFlags = 1 << 20
)

// NoPool marks an absent tier relation.
const NoPool placement.PoolID = -1

// Pool describes one pool. The embedded placement settings are the ones the
// snapshot's Cluster uses.
type Pool struct {
	placement.Pool
	Name    string
	Flags   PoolFlags
	MinSize uint8
	// MissingMergeAndResend reports that the pool encoding omitted the
	// pending PG count and all three resend epochs. In that case Ceph
	// defaults PGNumPending to PGNum and the resend epochs to zero.
	MissingMergeAndResend bool
	// PGNumPending is the PG count after a merge that is being prepared. It
	// equals PGNum otherwise or when MissingMergeAndResend is true.
	PGNumPending uint32
	// StripeWidth is the data size of one erasure-coded stripe in bytes.
	StripeWidth uint32
	// ErasureCodeProfile names the profile the pool was created with. See
	// Snapshot.ErasureCodeProfile.
	ErasureCodeProfile string
	// TierOf, ReadTier and WriteTier are NoPool when they are not set.
	TierOf, ReadTier, WriteTier placement.PoolID
	// LastForceResend holds the epochs after which clients must resend
	// requests to this pool. A cluster that serves older clients can store
	// separate epochs for clients without Nautilus or Luminous support.
	LastForceResend, LastForceResendPreNautilus, LastForceResendPreLuminous uint32
	// ShardMapping holds the shard that stores each erasure code chunk: data
	// chunks first, then coding chunks. In a pool with PoolSplitReads, nil
	// means that chunks and shards have the same order. Without that flag nil
	// says nothing about the order: a pool from before an upgrade to Umbrella
	// can lack the mapping its profile defines. The mapping serves reads that
	// address a shard directly and never changes a placement.Mapping.
	ShardMapping []placement.Shard
	// DataShards and CodingShards are the k and m of an erasure-coded pool.
	// Only Umbrella stores them and ShardMapping, starting when the cluster
	// requires that release.
	DataShards, CodingShards ShardCount
	// SnapSeq and Snaps describe pool snapshots. Snaps is ordered by ID.
	SnapSeq uint64
	Snaps   []PoolSnap
}

// ShardCount is a number of shards that a map can omit. The zero value means
// that the map stores none.
type ShardCount struct {
	N      uint8
	Stored bool
}

// PoolSnap is a named snapshot of a whole pool.
type PoolSnap struct {
	ID   uint64
	Name string
	// CreatedAt is the creation time in UTC with the nanosecond precision
	// stored in the map.
	CreatedAt time.Time
}

func (p Pool) clone() Pool {
	p.NonPrimaryShards = slices.Clone(p.NonPrimaryShards)
	p.ShardMapping = slices.Clone(p.ShardMapping)
	p.Snaps = slices.Clone(p.Snaps)
	return p
}

// A MON sends version 14 to clients with PGPOOL3 and OSDENC but without
// OSD_POOLRESEND. The other supported encodings start at version 29.
const (
	clientPoolVersion      = 14
	firstModernPoolVersion = 29
	poolVersion            = 33
)

// poolBody reads one pool. The ID is the key of the enclosing map.
func (r *reader) poolBody() Pool {
	// Check the version before the length, which the oldest encodings lack. A
	// monitor sends those to a session that did not negotiate newer features.
	if len(r.b) > 0 && r.b[0] != clientPoolVersion && r.b[0] < firstModernPoolVersion {
		r.fail(unsupported("pool", "encoding version %d", r.b[0]))
	}
	version, s := r.section("pool", poolVersion)
	var p Pool
	p.Type = placement.PoolType(s.u8())
	p.Size = s.u8()
	p.Rule = crush.RuleID(s.u8())
	p.ObjectHash = placement.StringHash(s.u8())
	p.PGNum, p.PGPNum = s.u32(), s.u32()
	s.bytes(8) // former localized PG counts
	s.u32()    // last change
	p.SnapSeq = s.u64()
	s.u32() // snapshot epoch
	p.Snaps = readList(s, 8+sectionHeader, (*reader).poolSnap)
	removed := s.count(16)
	s.bytes(removed * 16)
	s.u64() // owner
	p.Flags = PoolFlags(s.u64())
	s.u32() // former replay interval
	p.MinSize = s.u8()
	s.bytes(16)    // quotas
	s.skipFixed(8) // tiers of this pool
	p.TierOf = s.pool()
	s.u8() // cache mode
	p.ReadTier, p.WriteTier = s.pool(), s.pool()
	s.stringMap()   // former properties
	s.skipSection() // hit set parameters
	s.bytes(8)      // hit set period and count
	p.StripeWidth = s.u32()
	s.bytes(32) // cache tier targets and ages
	p.ErasureCodeProfile = s.text()
	if version == clientPoolVersion {
		p.MissingMergeAndResend = true
		p.PGNumPending = p.PGNum
	} else {
		s.poolTail(version, &p)
	}

	// A pool from before the snapshot mode was recorded has neither flag.
	const snapModes = PoolSelfManagedSnap | PoolPoolSnaps
	if p.SnapSeq > 0 && p.Flags&snapModes == 0 {
		if removed > 0 {
			p.Flags |= PoolSelfManagedSnap
		} else {
			p.Flags |= PoolPoolSnaps
		}
	}
	p.HashPSPool = p.Flags&PoolHashPSPool != 0
	p.ECOptimizations = p.Flags&PoolECOptimizations != 0
	// Optimized EC can exclude shards from primary selection. A v14
	// pool carries the flag but cannot say which shards are excluded.
	if version == clientPoolVersion && p.ECOptimizations {
		s.fail(unsupported("pool", "version 14 lacks non-primary shards for optimized EC"))
	}
	return p
}

// poolTail reads the fields after the profile in versions 29 and later.
func (s *reader) poolTail(version uint8, p *Pool) {
	p.LastForceResendPreLuminous = s.u32()
	s.bytes(4 + 8 + 4 + 4 + 1 + 1 + 4 + 4) // promotion and hit set settings
	s.skipSection()                        // options
	p.LastForceResendPreNautilus = s.u32()
	s.skipList(8, func() { // application metadata
		s.blob()
		s.stringMap()
	})
	s.bytes(8) // creation time
	s.bytes(8) // target PG counts
	p.PGNumPending = s.u32()
	s.bytes(8) // former merge epochs
	p.LastForceResend = s.u32()
	s.u8()          // autoscale mode
	s.skipSection() // last merge
	if version == 30 || version >= 31 && s.u8() != 0 {
		s.bytes(16) // stretch peering settings
	}
	if version >= 32 {
		for word := range 2 {
			bits := s.varint()
			for i := range 64 {
				if bits&(1<<i) != 0 {
					p.NonPrimaryShards = append(p.NonPrimaryShards, placement.Shard(word*64+i))
				}
			}
		}
	}
	if version >= 33 {
		p.ShardMapping = readList(s, 1, func(s *reader) placement.Shard { return placement.Shard(int8(s.u8())) })
		p.DataShards, p.CodingShards = s.shardCount(), s.shardCount()
	}
}

func (r *reader) shardCount() ShardCount {
	if r.u8() == 0 {
		return ShardCount{}
	}
	return ShardCount{N: r.u8(), Stored: true}
}

func (r *reader) poolSnap() PoolSnap {
	id := r.u64()
	_, s := r.section("pool snapshot", 2)
	s.u64() // repeated ID, the map key identifies the snapshot
	sec, nsec := s.u32(), s.u32()
	// time.Unix would silently carry an invalid fraction into the seconds.
	if nsec >= 1_000_000_000 {
		s.fail(corrupt(s.field, "invalid nanoseconds %d", nsec))
	}
	return PoolSnap{ID: id, Name: s.text(), CreatedAt: time.Unix(int64(sec), int64(nsec)).UTC()}
}
