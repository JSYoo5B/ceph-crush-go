package osdmap

import (
	"maps"
	"slices"
	"strconv"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// Flags holds the cluster-wide flag bits of a map. Bits without a constant
// here remain set.
type Flags uint32

// Cluster flags that affect client requests. The names follow the flag names
// in stock dumps.
const (
	FlagPauseRead       Flags = 1 << 2
	FlagPauseWrite      Flags = 1 << 3
	FlagSortBitwise     Flags = 1 << 15
	FlagRecoveryDeletes Flags = 1 << 19
)

// Release is the number of a Ceph release, for example 19 for Squid.
type Release uint8

// OSD describes one OSD. The embedded state is the one the snapshot's Cluster
// uses.
type OSD struct {
	placement.OSDState
	// StateBits holds all state bits as stored in the map.
	StateBits uint32
	// Addrs lists the addresses for clients in stored order. An OSD that is
	// down keeps its last addresses. A removed OSD has none.
	Addrs []Addr
}

// Snapshot is the state of a cluster's OSDMap at one epoch. It is immutable
// and safe for concurrent use. Create one with Decode or Snapshot.Apply.
type Snapshot struct {
	st      state
	cluster *placement.Cluster
}

func newSnapshot(st state) (*Snapshot, error) {
	spec := placement.Spec{
		Epoch:            st.id.Epoch,
		CRUSH:            st.crush,
		Pools:            make([]placement.Pool, 0, len(st.pools)),
		OSDs:             make([]placement.OSDState, len(st.osds)),
		PGUpmap:          ofKnownPools(st.pools, st.upmap),
		PGUpmapItems:     ofKnownPools(st.pools, st.upmapItems),
		PGUpmapPrimaries: ofKnownPools(st.pools, st.upmapPrimaries),
		PGTemp:           ofKnownPools(st.pools, st.pgTemp),
		PrimaryTemp:      ofKnownPools(st.pools, st.primaryTemp),
	}
	for _, id := range slices.Sorted(maps.Keys(st.pools)) {
		p := st.pools[id].Pool
		p.ID = id
		spec.Pools = append(spec.Pools, p)
	}
	for i, o := range st.osds {
		spec.OSDs[i] = o.placement()
	}
	c, err := placement.NewCluster(spec)
	if err != nil {
		return nil, err
	}
	return &Snapshot{st: st, cluster: c}, nil
}

// ofKnownPools drops overrides that a map can still hold for a deleted pool.
// They have no effect, and placement refuses references to missing pools.
func ofKnownPools[V any](pools map[placement.PoolID]Pool, m map[placement.PG]V) map[placement.PG]V {
	missing := func(pg placement.PG, _ V) bool {
		_, ok := pools[pg.Pool]
		return !ok
	}
	for pg, v := range m {
		if missing(pg, v) {
			m = maps.Clone(m)
			maps.DeleteFunc(m, missing)
			break
		}
	}
	return m
}

func (o osd) placement() placement.OSDState {
	return placement.OSDState{
		Exists:          o.state&osdExists != 0,
		Up:              o.state&osdUp != 0,
		Weight:          o.weight,
		PrimaryAffinity: o.affinity,
	}
}

// Identity returns the cluster and epoch of the snapshot.
func (s *Snapshot) Identity() Identity { return s.st.id }

// Placement returns the placement computation for this epoch. Every call
// returns the same immutable value.
func (s *Snapshot) Placement() *placement.Cluster { return s.cluster }

// CRUSH returns the CRUSH map of this epoch. Snapshots share it while updates
// leave it unchanged.
func (s *Snapshot) CRUSH() *crush.Map { return s.st.crush }

// Flags returns the cluster-wide flags.
func (s *Snapshot) Flags() Flags { return s.st.flags }

// RequiredRelease returns the oldest Ceph release that OSDs of the cluster
// may run.
func (s *Snapshot) RequiredRelease() Release { return s.st.release }

// PoolIDs returns the IDs of all pools in ascending order.
func (s *Snapshot) PoolIDs() []placement.PoolID {
	return slices.Sorted(maps.Keys(s.st.pools))
}

// Pool returns the pool with the given ID and whether it exists.
func (s *Snapshot) Pool(id placement.PoolID) (Pool, bool) {
	p, ok := s.st.pools[id]
	if !ok {
		return Pool{}, false
	}
	p = p.clone()
	p.ID = id
	p.Name = s.st.poolNames[id]
	return p, true
}

// PoolByName returns the pool with the given name and whether it exists. If
// a malformed map repeats a name, the highest pool ID wins as in stock Ceph.
func (s *Snapshot) PoolByName(name string) (Pool, bool) {
	found := NoPool
	for id, n := range s.st.poolNames {
		if n == name {
			found = max(found, id)
		}
	}
	return s.Pool(found)
}

// ErasureCodeProfile returns the settings of a named profile and whether it
// exists.
func (s *Snapshot) ErasureCodeProfile(name string) (map[string]string, bool) {
	p, ok := s.st.profiles[name]
	return maps.Clone(p), ok
}

// MaxOSD returns the size of the OSD vector. Every OSD ID is below it.
func (s *Snapshot) MaxOSD() int { return len(s.st.osds) }

// OSD returns the stored values of an OSD and whether the ID is within the
// map. Check Exists before using the OSD: a removed one keeps its weight.
func (s *Snapshot) OSD(id placement.OSD) (OSD, bool) {
	if id < 0 || int(id) >= len(s.st.osds) {
		return OSD{}, false
	}
	o := s.st.osds[id]
	return OSD{OSDState: o.placement(), StateBits: o.state, Addrs: slices.Clone(o.addrs)}, true
}

func utoa(v uint32) string { return strconv.FormatUint(uint64(v), 10) }
