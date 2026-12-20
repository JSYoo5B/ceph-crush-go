package crush

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math/big"
	"testing"
)

// The pinned digests are SHA-256 over the little-endian 64-bit entries of the
// tables __RH_LH_tbl (258 entries) and __LL_tbl (256 entries) in
// src/crush/crush_ln_table.h of Ceph v20.2.4
// (7f793731f1b39eb4f465e960113d2363c311b964).
const (
	pinnedRHLHDigest = "304b097c8de73930d785af5802b1f6b4e9827a69175038f910f6120565e8364c"
	pinnedLLDigest   = "56fecbea65b1d35d0d20f0327d783a870652a56356e9a5326b6ab16d6c31b6ca"
)

func tableDigest(v []uint64) string {
	b := make([]byte, 8*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint64(b[8*i:], x)
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// TestLnTablesPinned checks every entry of both tables against the pinned
// source.
func TestLnTablesPinned(t *testing.T) {
	if d := tableDigest(lnRHLH[:]); d != pinnedRHLHDigest {
		t.Errorf("lnRHLH digest %s, pinned %s", d, pinnedRHLHDigest)
	}
	if d := tableDigest(lnLL[:]); d != pinnedLLDigest {
		t.Errorf("lnLL digest %s, pinned %s", d, pinnedLLDigest)
	}
}

// TestRHLHDefinition checks the rounding rules for lnRHLH:
// ceiling reciprocals, floor logarithms computed at 256-bit precision, and
// the special final logarithm entry.
func TestRHLHDefinition(t *testing.T) {
	const prec = 256
	ln2 := lnBig(big.NewFloat(2).SetPrec(prec))
	scale := new(big.Float).SetPrec(prec).SetMantExp(big.NewFloat(1), 48)
	for k := uint64(0); k <= 128; k++ {
		d := 128 + k
		if r := lnRHLH[2*k]; r*d < 1<<55 || (r-1)*d >= 1<<55 {
			t.Errorf("reciprocal entry %d = %#x is not ceil(2^55/%d)", k, r, d)
		}
		want := uint64(1<<48 - 1<<32)
		if k < 128 {
			v := lnBig(new(big.Float).SetPrec(prec).Quo(
				new(big.Float).SetPrec(prec).SetUint64(d),
				new(big.Float).SetPrec(prec).SetUint64(128)))
			v.Quo(v, ln2)
			v.Mul(v, scale)
			want, _ = v.Uint64() // truncation is the floor for v >= 0
		}
		if got := lnRHLH[2*k+1]; got != want {
			t.Errorf("logarithm entry %d = %#x, want %#x", k, got, want)
		}
	}
}

// lnBig returns the natural logarithm of z, for z in [1, 2], at the
// precision of z, by the series ln z = 2 * atanh((z-1)/(z+1)).
func lnBig(z *big.Float) *big.Float {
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
	for n := int64(1); ; n += 2 {
		term.Quo(pow, new(big.Float).SetPrec(prec).SetInt64(n))
		sum.Add(sum, term)
		if term.Sign() == 0 || term.Cmp(limit) < 0 {
			break
		}
		pow.Mul(pow, s2)
	}
	return sum.Mul(sum, new(big.Float).SetPrec(prec).SetInt64(2))
}
