package convert

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// Pool flag bits of the pinned OSDMap encoding.
const (
	flagHashPSPool      = 1 << 0
	flagECOptimizations = 1 << 19
)

type osdDump struct {
	Epoch  *uint32 `json:"epoch"`
	MaxOSD *int32  `json:"max_osd"`
	Pools  []struct {
		Pool             *int64  `json:"pool"`
		Type             *uint8  `json:"type"`
		Size             *uint8  `json:"size"`
		CrushRule        *int32  `json:"crush_rule"`
		ObjectHash       *uint8  `json:"object_hash"`
		PGNum            *uint32 `json:"pg_num"`
		PGPlacementNum   *uint32 `json:"pg_placement_num"`
		Flags            *uint64 `json:"flags"`
		NonPrimaryShards *string `json:"nonprimary_shards"`
	} `json:"pools"`
	OSDs []struct {
		OSD             *int32   `json:"osd"`
		Up              *int     `json:"up"`
		Weight          *float64 `json:"weight"`
		PrimaryAffinity *float64 `json:"primary_affinity"`
	} `json:"osds"`
	PGUpmap []struct {
		PGID string  `json:"pgid"`
		OSDs []int32 `json:"osds"`
	} `json:"pg_upmap"`
	PGUpmapItems []struct {
		PGID     string `json:"pgid"`
		Mappings []struct {
			From int32 `json:"from"`
			To   int32 `json:"to"`
		} `json:"mappings"`
	} `json:"pg_upmap_items"`
	PGUpmapPrimaries []struct {
		PGID    string `json:"pgid"`
		Primary int32  `json:"primary_osd"`
	} `json:"pg_upmap_primaries"`
	PGTemp []struct {
		PGID string  `json:"pgid"`
		OSDs []int32 `json:"osds"`
	} `json:"pg_temp"`
	PrimaryTemp []json.RawMessage `json:"primary_temp"`
}

// OSDMap converts a stock JSON dump into a placement.Spec sharing the
// supplied CRUSH map m. The caller owns the decoded slices and maps.
// Conversion rejects incomplete pool or OSD entries, inexact weights and
// malformed overrides. Use placement.NewCluster for snapshot validation.
//
// An ID absent from the dump gets zero weight and default affinity.
// Use OSDMapStored when a removed OSD can retain its in-weight.
func OSDMap(raw []byte, m *crush.Map) (placement.Spec, error) {
	var d osdDump
	if err := json.Unmarshal(raw, &d); err != nil {
		return placement.Spec{}, fmt.Errorf("osd dump: %w", err)
	}
	if d.Epoch == nil || d.MaxOSD == nil || *d.MaxOSD < 0 {
		return placement.Spec{}, fmt.Errorf("osd dump: no epoch or max_osd")
	}
	s := placement.Spec{Epoch: *d.Epoch, CRUSH: m, OSDs: make([]placement.OSDState, *d.MaxOSD)}
	for i := range s.OSDs {
		s.OSDs[i].PrimaryAffinity = 0x10000
	}
	for _, o := range d.OSDs {
		if o.OSD == nil || o.Up == nil || o.Weight == nil || o.PrimaryAffinity == nil {
			return placement.Spec{}, fmt.Errorf("osd dump: incomplete OSD entry")
		}
		if *o.OSD < 0 || *o.OSD >= *d.MaxOSD {
			return placement.Spec{}, fmt.Errorf("osd dump: osd.%d outside max_osd", *o.OSD)
		}
		w, err := Fixed(*o.Weight)
		if err != nil {
			return placement.Spec{}, fmt.Errorf("osd.%d weight: %w", *o.OSD, err)
		}
		a, err := Fixed(*o.PrimaryAffinity)
		if err != nil {
			return placement.Spec{}, fmt.Errorf("osd.%d primary_affinity: %w", *o.OSD, err)
		}
		s.OSDs[*o.OSD] = placement.OSDState{Exists: true, Up: *o.Up != 0, Weight: w, PrimaryAffinity: a}
	}
	for _, p := range d.Pools {
		if p.Pool == nil || p.Type == nil || p.Size == nil || p.CrushRule == nil || p.ObjectHash == nil ||
			p.PGNum == nil || p.PGPlacementNum == nil || p.Flags == nil {
			return placement.Spec{}, fmt.Errorf("osd dump: incomplete pool entry")
		}
		// Squid dumps no nonprimary_shards and defines no ec_optimizations
		// flag; a pool without the field has neither.
		var shards []placement.Shard
		if p.NonPrimaryShards != nil {
			var err error
			if shards, err = ShardSet(*p.NonPrimaryShards); err != nil {
				return placement.Spec{}, fmt.Errorf("pool %d: %w", *p.Pool, err)
			}
		} else if *p.Flags&flagECOptimizations != 0 {
			return placement.Spec{}, fmt.Errorf("pool %d: ec_optimizations flag without nonprimary_shards", *p.Pool)
		}
		s.Pools = append(s.Pools, placement.Pool{
			ID:               placement.PoolID(*p.Pool),
			Type:             placement.PoolType(*p.Type),
			Size:             *p.Size,
			Rule:             crush.RuleID(*p.CrushRule),
			PGNum:            *p.PGNum,
			PGPNum:           *p.PGPlacementNum,
			ObjectHash:       placement.StringHash(*p.ObjectHash),
			HashPSPool:       *p.Flags&flagHashPSPool != 0,
			ECOptimizations:  *p.Flags&flagECOptimizations != 0,
			NonPrimaryShards: shards,
		})
	}
	for _, e := range d.PGUpmap {
		pg, err := PGID(e.PGID)
		if err != nil {
			return placement.Spec{}, err
		}
		if s.PGUpmap == nil {
			s.PGUpmap = map[placement.PG][]placement.OSD{}
		}
		s.PGUpmap[pg] = osds(e.OSDs)
	}
	for _, e := range d.PGUpmapItems {
		pg, err := PGID(e.PGID)
		if err != nil {
			return placement.Spec{}, err
		}
		if s.PGUpmapItems == nil {
			s.PGUpmapItems = map[placement.PG][]placement.UpmapItem{}
		}
		for _, it := range e.Mappings {
			s.PGUpmapItems[pg] = append(s.PGUpmapItems[pg], placement.UpmapItem{From: placement.OSD(it.From), To: placement.OSD(it.To)})
		}
	}
	for _, e := range d.PGUpmapPrimaries {
		pg, err := PGID(e.PGID)
		if err != nil {
			return placement.Spec{}, err
		}
		if s.PGUpmapPrimaries == nil {
			s.PGUpmapPrimaries = map[placement.PG]placement.OSD{}
		}
		s.PGUpmapPrimaries[pg] = placement.OSD(e.Primary)
	}
	for _, e := range d.PGTemp {
		pg, err := PGID(e.PGID)
		if err != nil {
			return placement.Spec{}, err
		}
		if s.PGTemp == nil {
			s.PGTemp = map[placement.PG][]placement.OSD{}
		}
		s.PGTemp[pg] = osds(e.OSDs)
	}
	if len(d.PrimaryTemp)%2 != 0 {
		return placement.Spec{}, fmt.Errorf("osd dump: primary_temp has %d elements", len(d.PrimaryTemp))
	}
	for i := 0; i < len(d.PrimaryTemp); i += 2 {
		var id string
		var osd int32
		if err := json.Unmarshal(d.PrimaryTemp[i], &id); err != nil {
			return placement.Spec{}, fmt.Errorf("primary_temp: %w", err)
		}
		if err := json.Unmarshal(d.PrimaryTemp[i+1], &osd); err != nil {
			return placement.Spec{}, fmt.Errorf("primary_temp: %w", err)
		}
		pg, err := PGID(id)
		if err != nil {
			return placement.Spec{}, err
		}
		if s.PrimaryTemp == nil {
			s.PrimaryTemp = map[placement.PG]placement.OSD{}
		}
		s.PrimaryTemp[pg] = placement.OSD(osd)
	}
	return s, nil
}

func osds(in []int32) []placement.OSD {
	out := make([]placement.OSD, len(in))
	for i, o := range in {
		out[i] = placement.OSD(o)
	}
	return out
}

// PGID parses a non-negative decimal pool ID and hexadecimal seed
// separated by a dot. It rejects malformed or out-of-range numbers.
// The pool's PG count is checked later by Cluster.Map.
func PGID(s string) (placement.PG, error) {
	pool, seed, ok := strings.Cut(s, ".")
	if !ok {
		return placement.PG{}, fmt.Errorf("PG ID %q", s)
	}
	p, err := strconv.ParseInt(pool, 10, 64)
	if err != nil || p < 0 {
		return placement.PG{}, fmt.Errorf("PG ID %q", s)
	}
	v, err := strconv.ParseUint(seed, 16, 32)
	if err != nil {
		return placement.PG{}, fmt.Errorf("PG ID %q", s)
	}
	return placement.PG{Pool: placement.PoolID(p), Seed: uint32(v)}, nil
}

// ShardSet parses a shard set printed as "{}" or "{1,2}".
func ShardSet(s string) ([]placement.Shard, error) {
	inner, ok := strings.CutPrefix(s, "{")
	if ok {
		inner, ok = strings.CutSuffix(inner, "}")
	}
	if !ok {
		return nil, fmt.Errorf("shard set %q", s)
	}
	if inner == "" {
		return nil, nil
	}
	var out []placement.Shard
	for _, f := range strings.Split(inner, ",") {
		v, err := strconv.ParseUint(strings.TrimSpace(f), 10, 7)
		if err != nil {
			return nil, fmt.Errorf("shard set %q", s)
		}
		out = append(out, placement.Shard(v))
	}
	return out, nil
}
