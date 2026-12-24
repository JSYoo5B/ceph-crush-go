package crush

// The CRUSH hash is Robert Jenkins' 96-bit mix applied to a fixed seed and
// fixed padding words. The seed, the padding words and the order in which
// inputs are mixed were determined from src/crush/hash.c of the pinned
// release.
const (
	hashSeed = 1315423911
	padX     = 231232
	padY     = 1232
)

// mix applies one round of Robert Jenkins' 96-bit mixing function and returns
// the updated words. Hashing dominates rule execution, so the nine steps are
// written out on local values instead of looping over the shift amounts.
func mix(a, b, c uint32) (uint32, uint32, uint32) {
	a = (a - b - c) ^ c>>13
	b = (b - c - a) ^ a<<8
	c = (c - a - b) ^ b>>13

	a = (a - b - c) ^ c>>12
	b = (b - c - a) ^ a<<16
	c = (c - a - b) ^ b>>5

	a = (a - b - c) ^ c>>3
	b = (b - c - a) ^ a<<10
	c = (c - a - b) ^ b>>15
	return a, b, c
}

// hash2 hashes two words.
func hash2(a, b uint32) uint32 {
	h := hashSeed ^ a ^ b
	x, y := uint32(padX), uint32(padY)
	a, b, h = mix(a, b, h)
	x, a, h = mix(x, a, h)
	b, y, h = mix(b, y, h)
	return h
}

// hash3 hashes three words.
func hash3(a, b, c uint32) uint32 {
	h := hashSeed ^ a ^ b ^ c
	x, y := uint32(padX), uint32(padY)
	a, b, h = mix(a, b, h)
	c, x, h = mix(c, x, h)
	y, a, h = mix(y, a, h)
	b, x, h = mix(b, x, h)
	y, c, h = mix(y, c, h)
	return h
}

// hash4 hashes four words.
func hash4(a, b, c, d uint32) uint32 {
	h := hashSeed ^ a ^ b ^ c ^ d
	x, y := uint32(padX), uint32(padY)
	a, b, h = mix(a, b, h)
	c, d, h = mix(c, d, h)
	a, x, h = mix(a, x, h)
	y, b, h = mix(y, b, h)
	c, x, h = mix(c, x, h)
	y, d, h = mix(y, d, h)
	return h
}

// Hash2 returns the CRUSH rjenkins1 hash of two 32-bit words. Placement uses
// it to mix a placement seed with a pool ID.
func Hash2(a, b uint32) uint32 { return hash2(a, b) }
