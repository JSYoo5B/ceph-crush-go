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

// mix is one round of Robert Jenkins' 96-bit mixing function. It updates the
// three words in place.
func mix(a, b, c *uint32) {
	for _, s := range [3][3]uint{{13, 8, 13}, {12, 16, 5}, {3, 10, 15}} {
		*a -= *b
		*a -= *c
		*a ^= *c >> s[0]
		*b -= *c
		*b -= *a
		*b ^= *a << s[1]
		*c -= *a
		*c -= *b
		*c ^= *b >> s[2]
	}
}

// hash2 hashes two words.
func hash2(a, b uint32) uint32 {
	h := hashSeed ^ a ^ b
	x, y := uint32(padX), uint32(padY)
	mix(&a, &b, &h)
	mix(&x, &a, &h)
	mix(&b, &y, &h)
	return h
}

// hash3 hashes three words.
func hash3(a, b, c uint32) uint32 {
	h := hashSeed ^ a ^ b ^ c
	x, y := uint32(padX), uint32(padY)
	mix(&a, &b, &h)
	mix(&c, &x, &h)
	mix(&y, &a, &h)
	mix(&b, &x, &h)
	mix(&y, &c, &h)
	return h
}

// hash4 hashes four words.
func hash4(a, b, c, d uint32) uint32 {
	h := hashSeed ^ a ^ b ^ c ^ d
	x, y := uint32(padX), uint32(padY)
	mix(&a, &b, &h)
	mix(&c, &d, &h)
	mix(&a, &x, &h)
	mix(&y, &b, &h)
	mix(&c, &x, &h)
	mix(&y, &d, &h)
	return h
}

// Hash2 returns the CRUSH rjenkins1 hash of two 32-bit words. Placement uses
// it to mix a placement seed with a pool ID.
func Hash2(a, b uint32) uint32 { return hash2(a, b) }
