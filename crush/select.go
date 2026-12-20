package crush

import (
	"math"
	"math/bits"
)

// lnFixed approximates 2^44 * log2(u+1) for u in [0, 0xffff] with the
// fixed-point method of the straw2 draw: normalize u+1 to 16 significant
// bits, take a coarse logarithm and reciprocal from lnRHLH, and correct the
// low bits with lnLL.
func lnFixed(u uint32) uint64 {
	v := u + 1 // in [1, 0x10000]
	exponent := uint64(15)
	if v&0x18000 == 0 {
		shift := bits.LeadingZeros32(v) - 16
		v <<= uint(shift)
		exponent -= uint64(shift)
	}
	// v is now in [0x8000, 0x10000].
	coarse := (v >> 8) << 1 // in [256, 512]
	reciprocal := lnRHLH[coarse-256]
	logarithm := lnRHLH[coarse-255]
	fine := (uint64(v) * reciprocal >> 48) & 0xff
	logarithm += lnLL[fine]
	return exponent<<44 + logarithm>>4
}

// straw2Draw returns the straw2 draw of one item: the scaled logarithm of a
// uniform hash value, shifted to be non-positive, divided by the item
// weight. The weight is read as a signed 32-bit value, as the pinned release
// does.
func straw2Draw(x uint32, hashID ItemID, r uint32, weight uint32) int64 {
	u := hash3(x, uint32(hashID), r) & 0xffff
	ln := int64(lnFixed(u)) - 0x1000000000000
	return ln / int64(int32(weight))
}

// pick selects one item of a non-empty bucket for input x and attempt
// value r. position is the index of the result being chosen; it selects the
// choose_args weight set.
func (e *execution) pick(b *bucket, r uint32, position int) (ItemID, error) {
	switch b.alg {
	case Uniform:
		return e.permutationPick(b, r), nil
	case List:
		return listPick(b, e.x, r), nil
	case Tree:
		return treePick(b, e.x, r)
	case Straw:
		return strawPick(b, e.x, r), nil
	default: // Straw2; NewMap admits no other value
		return e.straw2Pick(b, r, position), nil
	}
}

// permutationPick returns the item at position r mod size of a
// pseudo-random permutation of the bucket. The permutation is built by
// successive swaps: step p swaps slot p with slot p + hash(x, id, p) mod
// (size-p), and the final slot is never swapped. Only the steps up to the
// requested slot are computed.
func (e *execution) permutationPick(b *bucket, r uint32) ItemID {
	size := uint32(len(b.items))
	slot := r % size
	if slot == 0 {
		// Step 0 swaps slot 0 with slot hash mod size; for size 1 the hash
		// mod 1 is 0.
		return b.items[hash3(e.x, uint32(b.id), 0)%size]
	}
	perm := e.scratchPerm(int(size))
	for i := range perm {
		perm[i] = uint32(i)
	}
	for p := uint32(0); p <= slot; p++ {
		if p >= size-1 {
			break
		}
		j := hash3(e.x, uint32(b.id), p) % (size - p)
		perm[p], perm[p+j] = perm[p+j], perm[p]
	}
	return b.items[perm[slot]]
}

// listPick walks the list from the last item to the first and keeps an item
// when a hash scaled by the running weight sum falls below the item weight.
// When no item is kept, the first item is returned.
func listPick(b *bucket, x, r uint32) ItemID {
	for i := len(b.items) - 1; i >= 0; i-- {
		w := uint64(hash4(x, uint32(b.items[i]), r, uint32(b.id)) & 0xffff)
		w = w * uint64(b.sums[i]) >> 16
		if w < uint64(b.weights[i]) {
			return b.items[i]
		}
	}
	return b.items[0]
}

// treePick descends the binary tree from its root. At each interior node a
// hash scaled by the node weight selects the left child when it falls below
// the left child's weight. Node n has height equal to its trailing zero
// count; leaves are the odd nodes, and leaf n holds item n/2.
func treePick(b *bucket, x, r uint32) (ItemID, error) {
	n := uint32(len(b.nodes)) >> 1
	for n&1 == 0 {
		span := uint32(1) << (bits.TrailingZeros32(n) - 1)
		t := uint64(hash4(x, n, r, uint32(b.id))) * uint64(b.nodes[n]) >> 32
		if t < uint64(b.nodes[n-span]) {
			n -= span
		} else {
			n += span
		}
	}
	leaf := int(n >> 1)
	if leaf >= len(b.items) {
		// The pinned release reads past the item array here.
		return 0, unsupported(b.field(), "tree descent reached a leaf without an item")
	}
	return b.items[leaf], nil
}

// strawPick draws a straw for every item and returns the first item with
// the longest straw.
func strawPick(b *bucket, x, r uint32) ItemID {
	high := 0
	var highDraw uint64
	for i, item := range b.items {
		draw := uint64(hash3(x, uint32(item), r)&0xffff) * uint64(b.straws[i])
		if i == 0 || draw > highDraw {
			high, highDraw = i, draw
		}
	}
	return b.items[high]
}

// straw2Pick draws an exponentially distributed value for every item and
// returns the first item with the highest draw. Items of weight zero draw the
// minimum. choose_args of the bucket, when present, replace the hash IDs and
// the weights.
func (e *execution) straw2Pick(b *bucket, r uint32, position int) ItemID {
	ids, weights := b.items, b.weights
	if arg := e.argFor(b); arg != nil {
		if arg.ids != nil {
			ids = arg.ids
		}
		if n := len(arg.weightSets); n > 0 {
			weights = arg.weightSets[min(position, n-1)]
		}
	}
	high := 0
	var highDraw int64
	for i := range b.items {
		draw := int64(math.MinInt64)
		if weights[i] != 0 {
			draw = straw2Draw(e.x, ids[i], r, weights[i])
		}
		if i == 0 || draw > highDraw {
			high, highDraw = i, draw
		}
	}
	return b.items[high]
}

// isOut reports whether device item is rejected for input x by the weight
// vector. Devices beyond the vector or of weight zero are out, devices of
// weight 0x10000 or more are in, and a device of fractional weight is in
// when a hash of x and the device falls below its weight.
func (e *execution) isOut(item ItemID) bool {
	if int(item) >= len(e.weights) {
		return true
	}
	w := e.weights[item]
	switch {
	case w >= 0x10000:
		return false
	case w == 0:
		return true
	}
	return hash2(e.x, uint32(item))&0xffff >= w
}
