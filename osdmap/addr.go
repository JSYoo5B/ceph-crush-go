package osdmap

import (
	"encoding/binary"
	"net/netip"
	"strconv"
)

// AddrType is the protocol of an address as stored in the map.
type AddrType uint32

// Address types of the pinned encoding.
const (
	AddrNone   AddrType = 0
	AddrLegacy AddrType = 1 // Messenger v1
	AddrMsgr2  AddrType = 2 // Messenger v2
	AddrAny    AddrType = 3
)

// Addr is one address of an OSD. AddrPort is the zero value when the map
// stores an entry without an IP address.
type Addr struct {
	Type AddrType
	// Nonce distinguishes OSD processes that used the same address.
	Nonce    uint32
	AddrPort netip.AddrPort
}

// Address families as Linux daemons encode them.
const (
	familyNone  = 0
	familyInet  = 2
	familyInet6 = 10
)

// addrs reads the address list of one daemon.
func (r *reader) addrs() []Addr {
	if marker := r.u8(); r.err() == nil && marker != 2 {
		r.fail(unsupported(r.field, "address list marker %d", marker))
	}
	// An address has a marker, a section header, a type, a nonce and a length.
	n := r.count(1 + sectionHeader + 12)
	if n == 0 {
		return nil
	}
	out := make([]Addr, n)
	for i := range out {
		out[i] = r.addr()
	}
	return out
}

func (r *reader) addr() Addr {
	if marker := r.u8(); r.err() == nil && marker != 1 {
		r.fail(unsupported(r.field, "address marker %d", marker))
	}
	_, s := r.section(r.field+" address", 1)
	a := Addr{Type: AddrType(s.u32()), Nonce: s.u32()}
	sock := newReader(s.field, s.blob())
	sock.first = s.first
	if sock.remaining() == 0 {
		return a
	}
	// The family is little-endian. The rest is a sockaddr in network order.
	switch family := sock.u16(); family {
	case familyNone:
	case familyInet:
		port := sock.bytes(2)
		if ip, ok := netip.AddrFromSlice(sock.bytes(4)); ok {
			a.AddrPort = netip.AddrPortFrom(ip, binary.BigEndian.Uint16(port))
		}
	case familyInet6:
		port := sock.bytes(2)
		sock.bytes(4) // flow label
		ip, ok := netip.AddrFromSlice(sock.bytes(16))
		if scope := sock.u32(); scope != 0 {
			ip = ip.WithZone(strconv.FormatUint(uint64(scope), 10))
		}
		if ok {
			a.AddrPort = netip.AddrPortFrom(ip, binary.BigEndian.Uint16(port))
		}
	default:
		r.fail(unsupported(r.field, "address family %d", family))
	}
	return a
}
