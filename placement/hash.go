package placement

// The object name hash is determined from src/common/ceph_hash.cc at the
// pinned commit: Robert Jenkins' 96-bit lookup hash with a golden-ratio
// start and the length folded into the last block. The Go code was written
// independently.

func jenkinsMix(a, b, c uint32) (uint32, uint32, uint32) {
	a -= b + c
	a ^= c >> 13
	b -= c + a
	b ^= a << 8
	c -= a + b
	c ^= b >> 13
	a -= b + c
	a ^= c >> 12
	b -= c + a
	b ^= a << 16
	c -= a + b
	c ^= b >> 5
	a -= b + c
	a ^= c >> 3
	b -= c + a
	b ^= a << 10
	c -= a + b
	c ^= b >> 15
	return a, b, c
}

// le32 reads up to four bytes as a little-endian word, missing bytes zero.
func le32(p []byte) uint32 {
	var v uint32
	for i := len(p) - 1; i >= 0; i-- {
		v = v<<8 | uint32(p[i])
	}
	return v
}

func hashRJenkins(s []byte) uint32 {
	a, b, c := uint32(0x9e3779b9), uint32(0x9e3779b9), uint32(0)
	rest := s
	for len(rest) >= 12 {
		a += le32(rest[0:4])
		b += le32(rest[4:8])
		c += le32(rest[8:12])
		a, b, c = jenkinsMix(a, b, c)
		rest = rest[12:]
	}
	// The low byte of c carries the total length; the tail fills a, b and
	// the upper three bytes of c.
	c += uint32(len(s))
	a += le32(rest[:min(len(rest), 4)])
	if len(rest) > 4 {
		b += le32(rest[4:min(len(rest), 8)])
	}
	if len(rest) > 8 {
		c += le32(rest[8:]) << 8
	}
	_, _, c = jenkinsMix(a, b, c)
	return c
}

// objectHash hashes the locator string: the namespace and a 0x1f separator
// when the namespace is not empty, then the key or the object name.
func objectHash(namespace, name string) uint32 {
	// Typical names fit the array, which stays on the stack.
	var short [128]byte
	buf := short[:0]
	if namespace != "" {
		buf = append(buf, namespace...)
		buf = append(buf, 0x1f)
	}
	buf = append(buf, name...)
	return hashRJenkins(buf)
}
