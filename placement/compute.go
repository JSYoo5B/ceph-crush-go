package placement

import (
	"maps"
	"slices"

	"github.com/JSYoo5B/ceph-crush-go/crush"
)

// The placement steps are determined from src/osd/OSDMap.cc and
// src/osd/osd_types.cc at the pinned commit; the Go structure was written
// independently.

// fullAffinity is the primary affinity at and above which an OSD is never
// passed over as primary.
const fullAffinity = 0x10000

// stableMod reduces x to [0, n) so that growing n by one moves only the
// values of one bucket: values whose masked bits reach n fold onto the lower
// half of the mask.
func stableMod(x, n, mask uint32) uint32 {
	if x&mask < n {
		return x & mask
	}
	return x & (mask >> 1)
}

// ObjectToPG returns the PG for name in loc.Pool at the cluster epoch.
// It hashes loc.Key when set, otherwise name. A non-empty namespace and
// a 0x1f separator precede that string. The hash is reduced by PGNum
// using stable modulo. An unknown pool returns ErrNoPool.
func (c *Cluster) ObjectToPG(loc Locator, name string) (PG, error) {
	pg, _, err := c.ObjectToPGWithHash(loc, name)
	return pg, err
}

// ObjectToPGWithHash returns the same PG as [Cluster.ObjectToPG] and the
// 32-bit object hash before reduction by PGNum. Requests need this hash
// even when different objects map to the same PG. An unknown pool returns
// a zero PG, a zero hash and ErrNoPool.
func (c *Cluster) ObjectToPGWithHash(loc Locator, name string) (PG, uint32, error) {
	p, ok := c.pools[loc.Pool]
	if !ok {
		return PG{}, 0, ErrNoPool
	}
	key := loc.Key
	if key == "" {
		key = name
	}
	h := objectHash(loc.Namespace, key)
	return PG{Pool: loc.Pool, Seed: stableMod(h, p.PGNum, p.pgMask)}, h, nil
}

// Map computes the raw, up and acting sets for pg at the cluster epoch.
// The caller owns each returned slice.
//
// An unknown pool returns ErrNoPool. A seed at or above the pool's PGNum
// returns ErrPGOutOfRange. A rule that exceeds an execution limit or has
// an undefined selection returns an error wrapping crush.ErrUnsupported.
// On failure Map returns a zero Mapping.
func (c *Cluster) Map(pg PG) (Mapping, error) {
	p, ok := c.pools[pg.Pool]
	if !ok {
		return Mapping{}, ErrNoPool
	}
	if pg.Seed >= p.PGNum {
		return Mapping{}, ErrPGOutOfRange
	}
	raw, up, upPrimary, err := c.upSet(p, pg)
	if err != nil {
		return Mapping{}, err
	}
	acting, actingPrimary, primarySet := c.tempSet(p, pg)
	if len(acting) == 0 {
		acting = slices.Clone(up)
		if !primarySet {
			actingPrimary = upPrimary
		}
	}
	return Mapping{
		Epoch:         c.epoch,
		PG:            pg,
		Raw:           raw,
		Up:            up,
		UpPrimary:     upPrimary,
		Acting:        acting,
		ActingPrimary: actingPrimary,
		PrimaryShard:  c.primaryShard(p, pg, acting, actingPrimary),
	}, nil
}

// upSet computes the raw and up sets and the up primary of a PG in range.
func (c *Cluster) upSet(p *pool, pg PG) (raw, up []OSD, primary OSD, err error) {
	seed := p.placementSeed(pg.Seed)
	raw, err = c.rawSet(p, seed)
	if err != nil {
		return nil, nil, NoOSD, err
	}
	set := c.overridden(pg, raw)
	up = keep(p, set, c.usable)
	primary = firstOSD(up)
	if c.affinity {
		primary = c.preferByAffinity(p, seed, up, primary)
	}
	return raw, up, primary, nil
}

// primaryShard finds the shard of the acting primary of an erasure pool's
// PG. With ECOptimizations and a pg_temp entry the acting set is searched in
// the order pg_temp stores it (shards that can be primary first) and the
// position found is translated back to a shard with the arithmetic the
// pinned Tentacle release uses, which counts the shards after the
// non-primary ones as parity shards. Otherwise the shard is the first
// position of the primary in the acting set.
func (c *Cluster) primaryShard(p *pool, pg PG, acting []OSD, primary OSD) Shard {
	if p.Type != Erasure || primary == NoOSD {
		return NoShard
	}
	_, hasTemp := c.pgTemp[pg]
	reorder := hasTemp && p.ECOptimizations
	order := acting
	if reorder {
		order = make([]OSD, 0, len(acting))
		var back []OSD
		for shard, o := range acting {
			if shard < len(p.nonPrimary) && p.nonPrimary[shard] {
				back = append(back, o)
			} else {
				order = append(order, o)
			}
		}
		order = append(order, back...)
	}
	for i, o := range order {
		if o != primary {
			continue
		}
		if !reorder || i == 0 {
			return Shard(i)
		}
		parity := int(p.Size) - len(p.NonPrimaryShards) - 1
		if i > parity {
			return Shard(i - parity)
		}
		return Shard(i + int(p.Size) - parity - 1)
	}
	return NoShard
}

// ActingPGs scans every PG and returns those whose acting set contains
// osd, ordered by pool ID and seed. Passing NoOSD finds sets with holes.
// The caller owns the returned slice. With no matches it returns nil, nil.
// The first Map error stops the scan and discards partial results.
func (c *Cluster) ActingPGs(osd OSD) ([]PG, error) {
	ids := slices.Sorted(maps.Keys(c.pools))
	var out []PG
	for _, id := range ids {
		p := c.pools[id]
		for seed := range p.PGNum {
			pg := PG{Pool: id, Seed: seed}
			// The rule runs even when pg_temp decides the set, because its
			// error must stop the scan.
			_, acting, _, err := c.upSet(p, pg)
			if err != nil {
				return nil, err
			}
			if temp, _, _ := c.tempSet(p, pg); len(temp) > 0 {
				acting = temp
			}
			if slices.Contains(acting, osd) {
				out = append(out, pg)
			}
		}
	}
	return out, nil
}

// placementSeed is the CRUSH input of a PG: the seed reduced to the
// placement PG count, combined with the pool ID.
func (p *pool) placementSeed(seed uint32) uint32 {
	v := stableMod(seed, p.PGPNum, p.pgpMask)
	if p.HashPSPool {
		return crush.Hash2(v, uint32(p.ID))
	}
	return v + uint32(p.ID)
}

func (c *Cluster) exists(o OSD) bool {
	return o >= 0 && int(o) < len(c.osds) && c.osds[o].Exists
}

func (c *Cluster) usable(o OSD) bool {
	return c.exists(o) && c.osds[o].Up
}

// out reports an OSD ID within the map whose in-weight is zero.
func (c *Cluster) out(o OSD) bool {
	return o >= 0 && int(o) < len(c.osds) && c.weights[o] == 0
}

// keep filters a set by pred: a replicated pool drops the other members, an
// erasure pool keeps their positions as NoOSD.
func keep(p *pool, set []OSD, pred func(OSD) bool) []OSD {
	out := make([]OSD, 0, len(set))
	for _, o := range set {
		switch {
		case pred(o):
			out = append(out, o)
		case p.Type == Erasure:
			out = append(out, NoOSD)
		}
	}
	return out
}

func firstOSD(set []OSD) OSD {
	for _, o := range set {
		if o != NoOSD {
			return o
		}
	}
	return NoOSD
}

// rawSet runs the pool's rule for the pool size, with the pool's choose_args
// set, and removes OSDs that do not exist.
func (c *Cluster) rawSet(p *pool, seed uint32) ([]OSD, error) {
	items, err := c.crush.Execute(p.Rule, seed, int(p.Size), c.weights, int64(p.ID))
	if err != nil {
		return nil, err
	}
	set := make([]OSD, len(items))
	for i, it := range items {
		set[i] = OSD(it)
	}
	return keep(p, set, c.exists), nil
}

// overridden returns a read-only set for keep to filter into a new slice.
// A full upmap naming an out OSD cancels all three overrides.
func (c *Cluster) overridden(pg PG, raw []OSD) []OSD {
	set := raw
	if full, ok := c.upmap[pg]; ok {
		if slices.ContainsFunc(full, c.out) {
			return raw
		}
		set = full
	}
	items := c.upmapItems[pg]
	prim, hasPrimary := c.upmapPrimaries[pg]
	if len(items) == 0 && !hasPrimary {
		return set
	}
	// Neither the raw result nor the cluster's full upmap may be edited.
	set = slices.Clone(set)
	for _, it := range items {
		if slices.Contains(set, it.To) {
			continue
		}
		if c.out(it.To) {
			continue
		}
		if i := slices.Index(set, it.From); i >= 0 {
			set[i] = it.To
		}
	}
	if hasPrimary && prim >= 0 && int(prim) < len(c.osds) && !c.out(prim) {
		if i := slices.Index(set, prim); i > 0 {
			set[0], set[i] = prim, set[0]
		}
	}
	return set
}

// preferByAffinity picks the up primary by primary affinity when some member
// has a non-default affinity. Each member in order is accepted unless a hash
// of the placement seed and the OSD falls at or above its affinity; the first
// accepted member wins, or the first member when none is accepted. A
// replicated pool moves the chosen primary to the front of the set.
func (c *Cluster) preferByAffinity(p *pool, seed uint32, up []OSD, primary OSD) OSD {
	custom := false
	for _, o := range up {
		if o != NoOSD && c.osds[o].PrimaryAffinity != fullAffinity {
			custom = true
			break
		}
	}
	if !custom {
		return primary
	}
	pos := -1
	for i, o := range up {
		if o == NoOSD {
			continue
		}
		a := c.osds[o].PrimaryAffinity
		if a < fullAffinity && crush.Hash2(seed, uint32(o))>>16 >= a {
			if pos < 0 {
				pos = i
			}
			continue
		}
		pos = i
		break
	}
	if pos < 0 {
		return primary
	}
	chosen := up[pos]
	if p.Type == Replicated && pos > 0 {
		copy(up[1:pos+1], up[:pos])
		up[0] = chosen
	}
	return chosen
}

// tempSet returns the pg_temp set in shard order without unusable members,
// and the temporary primary: the primary_temp entry, or else the first
// member of the pg_temp entry in its stored order. primarySet reports
// whether either applied.
func (c *Cluster) tempSet(p *pool, pg PG) (set []OSD, primary OSD, primarySet bool) {
	primary = NoOSD
	stored, ok := c.pgTemp[pg]
	if ok {
		set = keep(p, stored, c.usable)
	}
	if pt, ok := c.primaryTemp[pg]; ok {
		if pt != -1 {
			primary, primarySet = pt, true
		}
	} else if first := firstOSD(set); first != NoOSD {
		primary, primarySet = first, true
	}
	if ok && p.ECOptimizations {
		set = shardOrder(p, set)
	}
	return set, primary, primarySet
}

// shardOrder restores the shard order of a pg_temp entry that a pool with
// ec_optimizations stores with its non-primary shards last.
func shardOrder(p *pool, stored []OSD) []OSD {
	out := make([]OSD, len(stored))
	front, back := 0, len(stored)-len(p.NonPrimaryShards)
	for shard := range out {
		if p.nonPrimary[shard] {
			out[shard] = stored[back]
			back++
		} else {
			out[shard] = stored[front]
			front++
		}
	}
	return out
}
