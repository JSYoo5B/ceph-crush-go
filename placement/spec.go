package placement

import "github.com/JSYoo5B/ceph-crush-go/crush"

// OSD identifies an OSD. OSD IDs are non-negative; NoOSD marks an empty
// position or a missing primary.
type OSD int32

// NoOSD is the CRUSH "none" value. Erasure-coded sets hold it in positions
// without an OSD, and results report it as the primary when there is none.
const NoOSD OSD = OSD(crush.None)

// PoolID identifies a pool by its non-negative OSDMap ID.
type PoolID int64

// PG identifies a placement group within a pool. Seed is the object hash
// reduced to the pool's PGNum. Cluster.Map derives the CRUSH input by
// applying PGPNum and mixing in the pool ID.
type PG struct {
	Pool PoolID
	Seed uint32
}

// PoolType is the type of a pool. The values are those of the pinned
// OSDMap encoding.
type PoolType uint8

// Replicated pools compact their sets when devices are removed.
// Erasure pools preserve shard positions using NoOSD.
const (
	Replicated PoolType = 1
	Erasure    PoolType = 3
)

// StringHash selects the function that hashes object names into placement
// seeds. The values are those of the pinned OSDMap encoding.
type StringHash uint8

// HashRJenkins is the only object hash NewCluster accepts. Set it
// explicitly on each Pool. The zero value is unsupported.
const HashRJenkins StringHash = 2

// Pool supplies placement settings for a unique pool ID. Size, Rule,
// PGNum, PGPNum and ObjectHash must describe the same OSDMap epoch.
type Pool struct {
	ID   PoolID
	Type PoolType
	// Size is the number of replicas, 1 to 255, or of shards, 1 to 128.
	Size uint8
	// Rule is the CRUSH rule of the pool; the map must have it. If
	// crush.Map.Execute refuses the rule, Cluster.Map fails for this pool.
	Rule crush.RuleID
	// PGNum and PGPNum are the pool's PG count and placement PG count
	// (pg_placement_num in stock dumps), 1 to 2^31.
	PGNum, PGPNum uint32
	// ObjectHash selects the hash for object names and locator keys.
	ObjectHash StringHash
	// HashPSPool is the pool's hashpspool flag: when set the placement seed
	// is hashed with the pool ID, otherwise the pool ID is added to it.
	HashPSPool bool
	// ECOptimizations is the pool's ec_optimizations flag. Only an erasure
	// pool can have it.
	ECOptimizations bool
	// NonPrimaryShards lists the shards that cannot be primary. Only a pool
	// with ECOptimizations can have them; each is in [0, Size) and appears
	// once.
	NonPrimaryShards []Shard
}

// OSDState is the placement state of one OSD.
type OSDState struct {
	// Exists and Up are the OSD's exists and up state bits. An OSD that is
	// up but does not exist counts as neither.
	Exists, Up bool
	// Weight is the OSD's in-weight in 16.16 fixed point: 0x10000 is fully
	// in, 0 is out. CRUSH receives it as the device weight, also for an OSD
	// that does not exist: removing an OSD keeps its in-weight in the map,
	// so pass the stored value rather than 0.
	Weight uint32
	// PrimaryAffinity is a 16.16 fixed-point value. Supply 0x10000 for
	// the Ceph default. Zero passes over this OSD during affinity
	// selection, although it can still be the fallback primary.
	PrimaryAffinity uint32
}

// UpmapItem proposes replacing the first occurrence of From with To.
// Cluster.Map skips the replacement if From is absent, To is already
// present or To is marked out.
type UpmapItem struct {
	From, To OSD
}

// Spec describes one OSDMap epoch. NewCluster shares the immutable CRUSH
// map and copies the mutable inputs it retains. Callers may reuse their
// slices and maps after construction.
//
// Every override must reference a known pool. Overrides with seeds outside
// the current PG count have no effect.
type Spec struct {
	// Epoch is the OSDMap epoch the value describes. It is reported with
	// each Mapping and is also available through Cluster.Epoch.
	Epoch uint32
	// CRUSH is the validated CRUSH map of the OSDMap.
	CRUSH *crush.Map
	Pools []Pool
	// OSDs holds the state of every OSD ID below the OSDMap's max_osd,
	// indexed by ID.
	OSDs []OSDState
	// PGUpmap replaces the whole set before down OSDs are filtered.
	// If any destination is out, all three upmap overrides for this PG
	// are ignored.
	PGUpmap map[PG][]OSD
	// PGUpmapItems applies replacements in slice order after PGUpmap.
	PGUpmapItems map[PG][]UpmapItem
	// PGUpmapPrimaries swaps a selected member into the first position
	// before down OSD filtering and primary affinity selection.
	PGUpmapPrimaries map[PG]OSD
	// PGTemp holds each entry in the order the OSDMap stores it. For a pool
	// with ECOptimizations that order puts the non-primary shards last, and
	// the computation restores the shard order. An in-range entry for
	// such a pool must contain exactly Size members.
	PGTemp map[PG][]OSD
	// PrimaryTemp overrides the acting primary independently of PGTemp.
	// Omit the entry when there is no override. OSD zero is a valid ID.
	PrimaryTemp map[PG]OSD
}

// Locator selects the pool and hash input for Cluster.ObjectToPG.
// A non-empty Key replaces the object name. A non-empty Namespace
// precedes the chosen string with a 0x1f separator. The API accepts
// no precomputed locator hash.
type Locator struct {
	Pool      PoolID
	Key       string
	Namespace string
}

// Mapping gives the placement of one PG at one epoch. The caller owns
// Raw, Up and Acting and can modify them independently. Replicated pools
// compact filtered sets. Erasure-coded pools keep holes as NoOSD.
type Mapping struct {
	// Epoch is the Spec epoch the mapping was computed from.
	Epoch uint32
	PG    PG
	// Raw is the CRUSH result with OSDs that do not exist removed (or, for
	// an erasure pool, replaced by NoOSD), before any override.
	Raw []OSD
	// Up contains usable members after upmap overrides. Primary affinity
	// can change UpPrimary. Replicated pools move the selected primary
	// to the front. Erasure-coded pools preserve shard positions.
	Up        []OSD
	UpPrimary OSD
	// Acting is the filtered pg_temp set in shard order, falling back to
	// Up when the set is empty. PrimaryTemp can change ActingPrimary
	// without changing Acting.
	Acting        []OSD
	ActingPrimary OSD
	// PrimaryShard identifies the acting primary for ordinary EC requests.
	// With optimized EC and pg_temp, the client searches in stored order
	// and translates the match to a shard. A replicated pool or an acting
	// primary with no matching position yields NoShard.
	//
	// It is not a read target. A client that reads from another OSD or directly
	// from one shard must determine the shard of that target itself.
	PrimaryShard Shard
}

// Shard identifies a position of an erasure-coded PG.
type Shard int8

// NoShard means the pool is replicated or the acting primary could
// not be located in the acting set.
const NoShard Shard = -1
