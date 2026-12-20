package convert

import (
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/JSYoo5B/ceph-crush-go/crush"
)

// crushMagic starts a binary CRUSH map.
const crushMagic = 0x00010000

// StoredBucket holds the item order and algorithm data read from a
// binary CRUSH bucket. Tree buckets store weights in TreeNodeWeights
// and leave Weights empty. Uniform buckets repeat their single weight
// for each item.
type StoredBucket struct {
	Algorithm       crush.Algorithm
	Items           []crush.ItemID
	Weights         []uint32
	ListSums        []uint32
	TreeNodeWeights []uint32
	StrawValues     []uint32
}

// StoredBuckets reads the bucket section of a stock binary CRUSH map.
// The caller owns the returned map and slices. Bad magic, truncated
// bucket data or an unknown algorithm return an error.
//
// The layout was determined from CrushWrapper::encode. Parsing stops
// before the rules and does not validate the rest of the map.
func StoredBuckets(bin []byte) (map[crush.ItemID]StoredBucket, error) {
	r := &reader{b: bin}
	if m := r.u32(); m != crushMagic {
		return nil, fmt.Errorf("crush map: magic %#x", m)
	}
	maxBuckets := int(int32(r.u32()))
	r.u32() // max_rules
	r.u32() // max_devices
	if r.err != nil || maxBuckets < 0 {
		return nil, fmt.Errorf("crush map: header: %v", r.err)
	}
	out := map[crush.ItemID]StoredBucket{}
	for range maxBuckets {
		if r.u32() == 0 {
			continue
		}
		id := crush.ItemID(int32(r.u32()))
		r.u16() // type
		alg := crush.Algorithm(r.u8())
		r.u8()  // hash
		r.u32() // weight
		size := int(r.u32())
		if r.err != nil || size > len(r.b)/4 {
			return nil, fmt.Errorf("crush map: bucket %d: size %d", id, size)
		}
		sb := StoredBucket{Algorithm: alg}
		for range size {
			sb.Items = append(sb.Items, crush.ItemID(int32(r.u32())))
		}
		switch alg {
		case crush.Uniform:
			w := r.u32()
			for range size {
				sb.Weights = append(sb.Weights, w)
			}
		case crush.List:
			for range size {
				sb.Weights = append(sb.Weights, r.u32())
				sb.ListSums = append(sb.ListSums, r.u32())
			}
		case crush.Tree:
			nodes := int(r.u8())
			for range nodes {
				sb.TreeNodeWeights = append(sb.TreeNodeWeights, r.u32())
			}
		case crush.Straw:
			for range size {
				sb.Weights = append(sb.Weights, r.u32())
				sb.StrawValues = append(sb.StrawValues, r.u32())
			}
		case crush.Straw2:
			for range size {
				sb.Weights = append(sb.Weights, r.u32())
			}
		default:
			return nil, fmt.Errorf("crush map: bucket %d: algorithm %d", id, alg)
		}
		if r.err != nil {
			return nil, fmt.Errorf("crush map: bucket %d: %v", id, r.err)
		}
		out[id] = sb
	}
	return out, nil
}

// CRUSHStored combines a JSON dump and binary export of the same map.
// It returns an error if the bucket IDs, algorithms, item order or
// separately encoded item weights disagree. Tree buckets use the
// dump's item weights and the binary map's node weights.
//
// The caller owns both results. The second lists buckets whose stored
// arrays differ from the derivation, in dump order. This can occur for
// shadow trees or straw buckets built under an older straw_calc_version.
func CRUSHStored(raw, bin []byte) (CRUSHMap, []crush.ItemID, error) {
	cm, err := CRUSH(raw)
	if err != nil {
		return CRUSHMap{}, nil, err
	}
	stored, err := StoredBuckets(bin)
	if err != nil {
		return CRUSHMap{}, nil, err
	}
	if len(stored) != len(cm.Spec.Buckets) {
		return CRUSHMap{}, nil, fmt.Errorf("crush map: %d stored buckets, %d in the dump", len(stored), len(cm.Spec.Buckets))
	}
	var differ []crush.ItemID
	for i := range cm.Spec.Buckets {
		b := &cm.Spec.Buckets[i]
		sb, ok := stored[b.ID]
		if !ok || sb.Algorithm != b.Algorithm || !slices.Equal(sb.Items, b.Items) {
			return CRUSHMap{}, nil, fmt.Errorf("crush map: bucket %d differs from the dump", b.ID)
		}
		if b.Algorithm == crush.Tree {
			sb.Weights = b.Weights // the tree stores item weights only in its nodes
		}
		if !slices.Equal(sb.Weights, b.Weights) {
			return CRUSHMap{}, nil, fmt.Errorf("crush map: bucket %d: stored weights %v, dump %v", b.ID, sb.Weights, b.Weights)
		}
		if !slices.Equal(sb.ListSums, b.ListSums) || !slices.Equal(sb.TreeNodeWeights, b.TreeNodeWeights) ||
			!slices.Equal(sb.StrawValues, b.StrawValues) {
			differ = append(differ, b.ID)
		}
		b.ListSums, b.TreeNodeWeights, b.StrawValues = sb.ListSums, sb.TreeNodeWeights, sb.StrawValues
	}
	return cm, differ, nil
}

// reader records the first short read and supplies zero bytes thereafter.
// Check err before using a decoded length or returning the result.
type reader struct {
	b   []byte
	err error
}

func (r *reader) take(n int) []byte {
	if r.err != nil {
		return make([]byte, n)
	}
	if len(r.b) < n {
		r.err = fmt.Errorf("truncated")
		return make([]byte, n)
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

func (r *reader) u8() uint8   { return r.take(1)[0] }
func (r *reader) u16() uint16 { return binary.LittleEndian.Uint16(r.take(2)) }
func (r *reader) u32() uint32 { return binary.LittleEndian.Uint32(r.take(4)) }
