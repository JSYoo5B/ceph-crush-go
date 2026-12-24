package placement

import (
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/internal/handoff"
)

// maxShards is the number of shards the signed byte of Shard can tell apart.
const maxShards = 128

// maxPGNum bounds PGNum and PGPNum so that the seed masks fit in 32 bits.
const maxPGNum = 1 << 31

// Cluster is a validated, immutable placement input. All methods are safe
// for concurrent use.
type Cluster struct {
	epoch   uint32
	crush   *crush.Map
	pools   map[PoolID]*pool
	osds    []OSDState
	weights []uint32 // CRUSH device weights, indexed by OSD ID
	// affinity is set when some OSD has a non-default primary affinity.
	affinity bool

	upmap          map[PG][]OSD
	upmapItems     map[PG][]UpmapItem
	upmapPrimaries map[PG]OSD
	pgTemp         map[PG][]OSD
	primaryTemp    map[PG]OSD
}

type pool struct {
	Pool
	pgMask, pgpMask uint32
	nonPrimary      []bool // by shard, for pools with ECOptimizations
}

// NewCluster validates a snapshot and returns an immutable Cluster.
// It shares s.CRUSH and copies the mutable data it needs. The caller
// is responsible for supplying the maps from a single epoch.
//
// On failure it returns nil and a *crush.InputError. A missing CRUSH map,
// inconsistent pool or shard settings, missing references or an oversized
// OSD vector wrap crush.ErrInvalidInput. Unsupported pool types, object
// hashes and in-range optimized EC pg_temp entries of the wrong length
// wrap crush.ErrUnsupported.
func NewCluster(s Spec) (*Cluster, error) {
	s.OSDs = slices.Clone(s.OSDs)
	s.PGUpmap = cloneSets(s.PGUpmap)
	s.PGUpmapItems = cloneSets(s.PGUpmapItems)
	s.PGUpmapPrimaries = maps.Clone(s.PGUpmapPrimaries)
	s.PGTemp = cloneSets(s.PGTemp)
	s.PrimaryTemp = maps.Clone(s.PrimaryTemp)
	return newCluster(nil, s)
}

func init() { handoff.NewCluster = newCluster }

// newCluster keeps the OSDs and overrides of s. It takes what prev derived
// from the same OSD slice, pools or override maps instead of computing or
// checking it again.
func newCluster(prev *Cluster, s Spec) (*Cluster, error) {
	if s.CRUSH == nil {
		return nil, invalid("CRUSH", "no CRUSH map")
	}
	if len(s.OSDs) > int(crush.None) {
		return nil, invalid("OSDs", "more OSDs than device IDs")
	}
	if prev == nil {
		prev = &Cluster{}
	}
	c := &Cluster{
		epoch:          s.Epoch,
		crush:          s.CRUSH,
		osds:           s.OSDs,
		upmap:          s.PGUpmap,
		upmapItems:     s.PGUpmapItems,
		upmapPrimaries: s.PGUpmapPrimaries,
		pgTemp:         s.PGTemp,
		primaryTemp:    s.PrimaryTemp,
	}
	if len(c.osds) > 0 && len(c.osds) == len(prev.osds) && &c.osds[0] == &prev.osds[0] {
		c.weights, c.affinity = prev.weights, prev.affinity
	} else {
		c.weights = make([]uint32, len(c.osds))
		for i, o := range c.osds {
			c.weights[i] = o.Weight
			if o.PrimaryAffinity != fullAffinity {
				c.affinity = true
			}
		}
	}
	samePools, err := c.addPools(prev, s.Pools)
	if err != nil {
		return nil, err
	}
	if err := c.checkOverrides(prev, samePools); err != nil {
		return nil, err
	}
	return c, nil
}

// addPools reports whether the pools have the settings they had in prev.
func (c *Cluster) addPools(prev *Cluster, pools []Pool) (same bool, err error) {
	same = len(pools) == len(prev.pools)
	c.pools = make(map[PoolID]*pool, len(pools))
	for i, p := range pools {
		np := prev.pools[p.ID]
		if np == nil || !reflect.DeepEqual(np.Pool, p) {
			np, same = nil, false
		}
		// Another CRUSH map can lack the rule of an unchanged pool.
		if np == nil || c.crush != prev.crush {
			if np, err = newPool(i, p, c.crush); err != nil {
				return false, err
			}
		}
		if _, dup := c.pools[p.ID]; dup {
			return false, invalid(fmt.Sprintf("Pools[%d]", i), "duplicate pool ID")
		}
		c.pools[p.ID] = np
	}
	return same, nil
}

func cloneSets[V any](m map[PG][]V) map[PG][]V {
	if m == nil {
		return nil
	}
	out := make(map[PG][]V, len(m))
	for k, v := range m {
		out[k] = slices.Clone(v)
	}
	return out
}

func newPool(index int, p Pool, m *crush.Map) (*pool, error) {
	field := fmt.Sprintf("Pools[%d]", index)
	np := &pool{Pool: p}
	np.NonPrimaryShards = slices.Clone(p.NonPrimaryShards)
	switch {
	case p.ID < 0:
		return nil, invalid(field+".ID", "negative pool ID")
	case p.Type != Replicated && p.Type != Erasure:
		return nil, unsupported(field+".Type", fmt.Sprintf("pool type %d", p.Type))
	case p.Size == 0:
		return nil, invalid(field+".Size", "zero size")
	case p.Type == Erasure && p.Size > maxShards:
		return nil, unsupported(field+".Size", fmt.Sprintf("%d shards exceed the limit of %d", p.Size, maxShards))
	case p.PGNum == 0 || p.PGNum > maxPGNum:
		return nil, invalid(field+".PGNum", "PG count out of range")
	case p.PGPNum == 0 || p.PGPNum > maxPGNum:
		return nil, invalid(field+".PGPNum", "placement PG count out of range")
	case p.ObjectHash != HashRJenkins:
		return nil, unsupported(field+".ObjectHash", fmt.Sprintf("object hash %d", p.ObjectHash))
	case p.ECOptimizations && p.Type != Erasure:
		return nil, invalid(field+".ECOptimizations", "only an erasure-coded pool has ec_optimizations")
	case len(p.NonPrimaryShards) > 0 && !p.ECOptimizations:
		return nil, invalid(field+".NonPrimaryShards", "non-primary shards without ec_optimizations")
	}
	if _, ok := m.RuleType(p.Rule); !ok {
		return nil, invalid(field+".Rule", fmt.Sprintf("rule %d is not in the CRUSH map", p.Rule))
	}
	np.pgMask = seedMask(p.PGNum)
	np.pgpMask = seedMask(p.PGPNum)
	if p.ECOptimizations {
		np.nonPrimary = make([]bool, p.Size)
		for _, sh := range p.NonPrimaryShards {
			if sh < 0 || int(sh) >= int(p.Size) || np.nonPrimary[sh] {
				return nil, invalid(field+".NonPrimaryShards", fmt.Sprintf("shard %d out of range or repeated", sh))
			}
			np.nonPrimary[sh] = true
		}
	}
	return np, nil
}

// seedMask is the smallest all-ones mask that covers n-1.
func seedMask(n uint32) uint32 {
	mask := uint32(0)
	for mask < n-1 {
		mask = mask<<1 | 1
	}
	return mask
}

// checkOverrides accepts entries beyond the current PG count. Map rejects
// those seeds before accessing the override, including any stale shard list.
// With the pools of prev, the tables taken from prev need no second check.
func (c *Cluster) checkOverrides(prev *Cluster, samePools bool) error {
	poolOf := func(field string, pg PG) (*pool, error) {
		p, ok := c.pools[pg.Pool]
		if !ok {
			return nil, invalid(field, fmt.Sprintf("PG %d.%x of a missing pool", pg.Pool, pg.Seed))
		}
		return p, nil
	}
	if !samePools || !sameMap(c.upmap, prev.upmap) {
		for pg := range c.upmap {
			if _, err := poolOf("PGUpmap", pg); err != nil {
				return err
			}
		}
	}
	if !samePools || !sameMap(c.upmapItems, prev.upmapItems) {
		for pg := range c.upmapItems {
			if _, err := poolOf("PGUpmapItems", pg); err != nil {
				return err
			}
		}
	}
	if !samePools || !sameMap(c.upmapPrimaries, prev.upmapPrimaries) {
		for pg := range c.upmapPrimaries {
			if _, err := poolOf("PGUpmapPrimaries", pg); err != nil {
				return err
			}
		}
	}
	if !samePools || !sameMap(c.primaryTemp, prev.primaryTemp) {
		for pg := range c.primaryTemp {
			if _, err := poolOf("PrimaryTemp", pg); err != nil {
				return err
			}
		}
	}
	if samePools && sameMap(c.pgTemp, prev.pgTemp) {
		return nil
	}
	for pg, set := range c.pgTemp {
		p, err := poolOf("PGTemp", pg)
		if err != nil {
			return err
		}
		if p.ECOptimizations && pg.Seed < p.PGNum && len(set) != int(p.Size) {
			return unsupported("PGTemp", fmt.Sprintf("PG %d.%x: %d entries for pool size %d", pg.Pool, pg.Seed, len(set), p.Size))
		}
	}
	return nil
}

// sameMap reports whether both are one map, not merely equal.
func sameMap[V any](a, b map[PG]V) bool {
	return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
}

// Epoch returns the OSDMap epoch supplied to NewCluster.
func (c *Cluster) Epoch() uint32 { return c.epoch }
