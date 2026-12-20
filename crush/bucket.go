package crush

import (
	"fmt"
	"math/bits"
	"slices"
)

// setBuckets builds the index before resolving references so a parent can appear
// before its children in the input.
func (m *Map) setBuckets(in []Bucket) error {
	count := 0
	for i, b := range in {
		if b.ID >= 0 {
			return invalid(fmt.Sprintf("buckets[%d].id", i), fmt.Sprintf("%d is not a bucket ID", b.ID))
		}
		if int64(-1-int64(b.ID)) >= maxBuckets {
			return unsupported(fmt.Sprintf("buckets[%d].id", i), fmt.Sprintf("bucket index of %d exceeds %d", b.ID, maxBuckets))
		}
		count = max(count, int(-1-b.ID)+1)
	}
	m.buckets = make([]*bucket, count)
	for i, b := range in {
		field := fmt.Sprintf("buckets[%d]", i)
		nb, err := newBucket(field, b)
		if err != nil {
			return err
		}
		if m.buckets[nb.index] != nil {
			return invalid(field+".id", fmt.Sprintf("duplicate bucket ID %d", b.ID))
		}
		m.buckets[nb.index] = nb
	}
	for _, b := range m.buckets {
		if b == nil {
			continue
		}
		for j, item := range b.items {
			if err := m.checkItem(fmt.Sprintf("%s.items[%d]", b.field(), j), item); err != nil {
				return err
			}
		}
	}
	return m.checkAcyclic()
}

// checkItem checks that item names a device below MaxDevices or an existing
// bucket.
func (m *Map) checkItem(field string, item ItemID) error {
	if item >= 0 {
		if item >= ItemID(m.maxDevices) {
			return invalid(field, fmt.Sprintf("device %d is not below max_devices %d", item, m.maxDevices))
		}
		return nil
	}
	if m.bucketByID(item) == nil {
		return invalid(field, fmt.Sprintf("bucket %d does not exist", item))
	}
	return nil
}

func (m *Map) bucketByID(id ItemID) *bucket {
	if id >= 0 {
		return nil
	}
	i := int(-1 - int64(id))
	if i >= len(m.buckets) {
		return nil
	}
	return m.buckets[i]
}

// checkAcyclic refuses a bucket that contains itself directly or
// indirectly; descending through such a bucket never ends.
func (m *Map) checkAcyclic() error {
	const (
		unvisited = iota
		active
		done
	)
	state := make([]uint8, len(m.buckets))
	var visit func(b *bucket) error
	visit = func(b *bucket) error {
		switch state[b.index] {
		case active:
			return invalid(b.field(), "bucket is part of a cycle")
		case done:
			return nil
		}
		state[b.index] = active
		for _, item := range b.items {
			if item < 0 {
				if err := visit(m.bucketByID(item)); err != nil {
					return err
				}
			}
		}
		state[b.index] = done
		return nil
	}
	for _, b := range m.buckets {
		if b != nil {
			if err := visit(b); err != nil {
				return err
			}
		}
	}
	return nil
}

func newBucket(field string, b Bucket) (*bucket, error) {
	nb := &bucket{
		id:      b.ID,
		index:   int(-1 - b.ID),
		typ:     b.Type,
		alg:     b.Algorithm,
		items:   slices.Clone(b.Items),
		weights: slices.Clone(b.Weights),
	}
	if b.Type == 0 {
		return nil, invalid(field+".type", "bucket type 0 is the device type")
	}
	if b.Hash != RJenkins1 {
		return nil, unsupported(field+".hash", fmt.Sprintf("hash %d is not defined", b.Hash))
	}
	n := len(b.Items)
	if len(b.Weights) != n {
		return nil, invalid(field+".weights", fmt.Sprintf("%d weights for %d items", len(b.Weights), n))
	}
	extra := map[string]int{"list_sums": len(b.ListSums), "tree_node_weights": len(b.TreeNodeWeights), "straw_values": len(b.StrawValues)}
	used := ""
	switch b.Algorithm {
	case Uniform:
		for i, w := range b.Weights {
			if w != b.Weights[0] {
				return nil, invalid(fmt.Sprintf("%s.weights[%d]", field, i), "uniform bucket items must share one weight")
			}
		}
	case List:
		used = "list_sums"
		if len(b.ListSums) != n {
			return nil, invalid(field+".list_sums", fmt.Sprintf("%d sums for %d items", len(b.ListSums), n))
		}
		nb.sums = slices.Clone(b.ListSums)
	case Tree:
		used = "tree_node_weights"
		nodes := len(b.TreeNodeWeights)
		if n == 0 {
			if nodes != 0 {
				return nil, invalid(field+".tree_node_weights", "an empty tree has no nodes")
			}
		} else {
			if nodes > maxTreeNodes {
				return nil, unsupported(field+".tree_node_weights", fmt.Sprintf("%d nodes exceed %d", nodes, maxTreeNodes))
			}
			if nodes < 2 || bits.OnesCount(uint(nodes)) != 1 || 2*n-1 >= nodes {
				return nil, invalid(field+".tree_node_weights", fmt.Sprintf("%d nodes do not form a tree for %d items", nodes, n))
			}
		}
		nb.nodes = slices.Clone(b.TreeNodeWeights)
	case Straw:
		used = "straw_values"
		if len(b.StrawValues) != n {
			return nil, invalid(field+".straw_values", fmt.Sprintf("%d straws for %d items", len(b.StrawValues), n))
		}
		nb.straws = slices.Clone(b.StrawValues)
	case Straw2:
	default:
		return nil, unsupported(field+".algorithm", fmt.Sprintf("algorithm %d is not defined", b.Algorithm))
	}
	for name, l := range extra {
		if name != used && l != 0 {
			return nil, invalid(field+"."+name, fmt.Sprintf("not used by algorithm %d", b.Algorithm))
		}
	}
	return nb, nil
}
