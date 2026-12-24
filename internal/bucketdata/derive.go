package bucketdata

import (
	"fmt"
	"math"
	"math/big"
	"math/bits"
	"slices"

	"github.com/JSYoo5B/ceph-crush-go/crush"
)

// maxTreeNodes is the largest node count crush.NewMap accepts for a tree.
const maxTreeNodes = 128

// ListSums returns a new slice of inclusive running sums for a list bucket.
// It reads weights in item order and returns an error wrapping
// crush.ErrInvalidInput if a sum exceeds 32 bits.
func ListSums(weights []uint32) ([]uint32, error) {
	sums := make([]uint32, len(weights))
	var total uint32
	for i, w := range weights {
		s, carry := bits.Add32(total, w, 0)
		if carry != 0 {
			return nil, invalid(fmt.Sprintf("weights[%d]", i), "list weight sum exceeds 32 bits")
		}
		total = s
		sums[i] = total
	}
	return sums, nil
}

// TreeNodeWeights builds a new node array for a tree created in one step.
// Item i occupies leaf 2*i+1. Each interior node sums the leaves below it.
// An empty input returns nil, nil. For an existing tree, supply its stored
// nodes directly because incremental construction can leave different values.
//
// The error wraps crush.ErrUnsupported for more than 64 items and
// crush.ErrInvalidInput for a total weight exceeding 32 bits.
func TreeNodeWeights(weights []uint32) ([]uint32, error) {
	n := len(weights)
	if n == 0 {
		return nil, nil
	}
	nodes := 2
	for nodes < 2*n {
		nodes *= 2
	}
	if nodes > maxTreeNodes {
		return nil, unsupported("weights", fmt.Sprintf("%d items need more than %d tree nodes", n, maxTreeNodes))
	}
	var total uint64
	for _, w := range weights {
		total += uint64(w)
	}
	if total > math.MaxUint32 {
		return nil, invalid("weights", "tree weight sum exceeds 32 bits")
	}
	out := make([]uint32, nodes)
	for i, w := range weights {
		out[2*i+1] = w
	}
	// Interior node n of height h covers the leaves in (n - 2^h, n + 2^h).
	for h := 1; 1<<h < nodes; h++ {
		for node := 1 << h; node < nodes; node += 1 << (h + 1) {
			half := 1 << (h - 1)
			out[node] = out[node-half] + out[node+half]
		}
	}
	return out, nil
}

// StrawValues derives straw lengths for a bucket built in one step.
// It returns a new slice in the original item order and leaves weights
// unchanged. Use the straw_calc_version in effect when the bucket was
// built. Changing the tunable alone does not update stored lengths.
//
// An unsupported version (anything other than 0 or 1), a power outside
// the supported range or a length exceeding 32 bits returns an error
// wrapping crush.ErrUnsupported.
func StrawValues(weights []uint32, version uint8) ([]uint32, error) {
	if version > 1 {
		return nil, unsupported("straw_calc_version", fmt.Sprintf("%d is not defined", version))
	}
	n := len(weights)
	// Equal weights retain their map order. Write lengths back by item index.
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		switch {
		case weights[a] < weights[b]:
			return -1
		case weights[a] > weights[b]:
			return 1
		}
		return 0
	})
	straws := make([]uint32, n)
	straw := 1.0
	var below, lastW float64
	left := n
	for i := 0; i < n; {
		cur := weights[order[i]]
		if cur == 0 {
			straws[order[i]] = 0
			i++
			if version >= 1 {
				left--
			}
			continue
		}
		scaled := straw * 0x10000
		if !(scaled >= 0 && scaled < 1<<32) {
			return nil, unsupported(fmt.Sprintf("weights[%d]", order[i]), "straw value does not fit in 32 bits")
		}
		straws[order[i]] = uint32(scaled)
		i++
		if i == n {
			break
		}
		prev, next := weights[order[i-1]], weights[order[i]]
		// Version 0 advances by equal-weight groups. Version 1 accounts
		// for each item separately, including zero weights above.
		if version == 0 {
			if next == prev {
				continue
			}
			below += float64((float64(prev) - lastW) * float64(left))
			for j := i; j < n && weights[order[j]] == next; j++ {
				left--
			}
		} else {
			below += float64((float64(prev) - lastW) * float64(left))
			left--
		}
		// The stock builder multiplies an int count by an unsigned weight
		// difference in 32-bit unsigned arithmetic before converting.
		nextW := float64(uint32(left) * (next - prev))
		pBelow := below / (below + nextW)
		p, err := correctlyRoundedPow(1.0/pBelow, 1.0/float64(left))
		if err != nil {
			return nil, err
		}
		straw *= p
		lastW = float64(prev)
	}
	return straws, nil
}

// powPrecision is the working precision of correctlyRoundedPow. The result
// is rounded once from a value accurate to far more than the 53 bits of a
// double, so it is the correctly rounded power except in cases closer to a
// rounding boundary than 2^-180 relative.
const powPrecision = 240

// correctlyRoundedPow returns base^exp rounded to the nearest double, for a
// finite base >= 1 and an exponent in (0, 1].
func correctlyRoundedPow(base, exp float64) (float64, error) {
	if math.IsNaN(base) || math.IsInf(base, 0) || base < 1 || !(exp > 0 && exp <= 1) {
		return 0, unsupported("weights", fmt.Sprintf("straw power %v^%v is outside the computed range", base, exp))
	}
	if base == 1 {
		return 1, nil
	}
	v := new(big.Float).SetPrec(powPrecision).SetFloat64(base)
	l := bigLn(v)
	l.Mul(l, new(big.Float).SetPrec(powPrecision).SetFloat64(exp))
	r, _ := bigExp(l).Float64()
	return r, nil
}

// bigLn returns ln(v) for v >= 1 at the precision of v, as
// e*ln2 + ln(m) with v = m * 2^e and m in [1, 2).
func bigLn(v *big.Float) *big.Float {
	prec := v.Prec()
	m := new(big.Float).SetPrec(prec)
	e := v.MantExp(m) // v = m * 2^e with m in [0.5, 1)
	m.SetMantExp(m, 1)
	e--
	r := atanhLn(m)
	if e != 0 {
		ln2 := atanhLn(new(big.Float).SetPrec(prec).SetInt64(2))
		r.Add(r, ln2.Mul(ln2, new(big.Float).SetPrec(prec).SetInt64(int64(e))))
	}
	return r
}

// atanhLn returns ln(z) for z in [1, 2] as 2*atanh((z-1)/(z+1)).
func atanhLn(z *big.Float) *big.Float {
	prec := z.Prec()
	one := new(big.Float).SetPrec(prec).SetInt64(1)
	s := new(big.Float).SetPrec(prec).Quo(
		new(big.Float).SetPrec(prec).Sub(z, one),
		new(big.Float).SetPrec(prec).Add(z, one))
	s2 := new(big.Float).SetPrec(prec).Mul(s, s)
	sum := new(big.Float).SetPrec(prec)
	pow := new(big.Float).SetPrec(prec).Set(s)
	term := new(big.Float).SetPrec(prec)
	limit := new(big.Float).SetPrec(prec).SetMantExp(one, -int(prec)-8)
	for k := int64(1); ; k += 2 {
		term.Quo(pow, new(big.Float).SetPrec(prec).SetInt64(k))
		sum.Add(sum, term)
		if term.Sign() == 0 || term.Cmp(limit) < 0 {
			break
		}
		pow.Mul(pow, s2)
	}
	return sum.Mul(sum, new(big.Float).SetPrec(prec).SetInt64(2))
}

// bigExp returns e^v for v >= 0 at the precision of v. It halves v until it
// is below 2^-8, sums the Taylor series and squares the result back.
func bigExp(v *big.Float) *big.Float {
	prec := v.Prec()
	x := new(big.Float).SetPrec(prec).Set(v)
	halvings := 0
	small := new(big.Float).SetPrec(prec).SetMantExp(big.NewFloat(1), -8)
	for x.Cmp(small) > 0 {
		x.SetMantExp(x, -1)
		halvings++
	}
	work := prec + uint(halvings) + 16
	x.SetPrec(work)
	one := new(big.Float).SetPrec(work).SetInt64(1)
	sum := new(big.Float).SetPrec(work).SetInt64(1)
	term := new(big.Float).SetPrec(work).SetInt64(1)
	limit := new(big.Float).SetPrec(work).SetMantExp(one, -int(work)-8)
	for k := int64(1); ; k++ {
		term.Mul(term, x)
		term.Quo(term, new(big.Float).SetPrec(work).SetInt64(k))
		sum.Add(sum, term)
		if term.Sign() == 0 || term.Cmp(limit) < 0 {
			break
		}
	}
	for range halvings {
		sum.Mul(sum, sum)
	}
	return sum.SetPrec(prec)
}

func invalid(field, reason string) error {
	return &crush.InputError{Field: field, Reason: reason, Err: crush.ErrInvalidInput}
}

func unsupported(field, reason string) error {
	return &crush.InputError{Field: field, Reason: reason, Err: crush.ErrUnsupported}
}
