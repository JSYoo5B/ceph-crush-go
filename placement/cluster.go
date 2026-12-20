package placement

import (
	"fmt"
	"maps"
	"slices"

	"github.com/JSYoo5B/ceph-crush-go/crush"
)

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
	if s.CRUSH == nil {
		return nil, invalid("CRUSH", "no CRUSH map")
	}
	c := &Cluster{
		epoch:          s.Epoch,
		crush:          s.CRUSH,
		pools:          make(map[PoolID]*pool, len(s.Pools)),
		osds:           slices.Clone(s.OSDs),
		upmap:          cloneSets(s.PGUpmap),
		upmapItems:     cloneSets(s.PGUpmapItems),
		upmapPrimaries: maps.Clone(s.PGUpmapPrimaries),
		pgTemp:         cloneSets(s.PGTemp),
		primaryTemp:    maps.Clone(s.PrimaryTemp),
	}
	if len(c.osds) > int(crush.None) {
		return nil, invalid("OSDs", "more OSDs than device IDs")
	}
	c.weights = make([]uint32, len(c.osds))
	for i, o := range c.osds {
		c.weights[i] = o.Weight
		if o.PrimaryAffinity != fullAffinity {
			c.affinity = true
		}
	}
	for i, p := range s.Pools {
		field := fmt.Sprintf("Pools[%d]", i)
		np, err := newPool(field, p, s.CRUSH)
		if err != nil {
			return nil, err
		}
		if _, dup := c.pools[p.ID]; dup {
			return nil, invalid(field, "duplicate pool ID")
		}
		c.pools[p.ID] = np
	}
	if err := c.checkOverrides(); err != nil {
		return nil, err
	}
	return c, nil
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

func newPool(field string, p Pool, m *crush.Map) (*pool, error) {
	np := &pool{Pool: p}
	np.NonPrimaryShards = slices.Clone(p.NonPrimaryShards)
	switch {
	case p.ID < 0:
		return nil, invalid(field+".ID", "negative pool ID")
	case p.Type != Replicated && p.Type != Erasure:
		return nil, unsupported(field+".Type", fmt.Sprintf("pool type %d", p.Type))
	case p.Size == 0:
		return nil, invalid(field+".Size", "zero size")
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
			if int(sh) >= int(p.Size) || np.nonPrimary[sh] {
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
func (c *Cluster) checkOverrides() error {
	poolOf := func(field string, pg PG) (*pool, error) {
		p, ok := c.pools[pg.Pool]
		if !ok {
			return nil, invalid(field, fmt.Sprintf("PG %d.%x of a missing pool", pg.Pool, pg.Seed))
		}
		return p, nil
	}
	for pg := range c.upmap {
		if _, err := poolOf("PGUpmap", pg); err != nil {
			return err
		}
	}
	for pg := range c.upmapItems {
		if _, err := poolOf("PGUpmapItems", pg); err != nil {
			return err
		}
	}
	for pg := range c.upmapPrimaries {
		if _, err := poolOf("PGUpmapPrimaries", pg); err != nil {
			return err
		}
	}
	for pg := range c.primaryTemp {
		if _, err := poolOf("PrimaryTemp", pg); err != nil {
			return err
		}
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

// Epoch returns the OSDMap epoch supplied to NewCluster.
func (c *Cluster) Epoch() uint32 { return c.epoch }
