package osdmap

import (
	"encoding/hex"
	"fmt"
	"hash/crc32"
)

// The layouts in this package were determined from src/osd/OSDMap.cc,
// src/osd/osd_types.cc, src/msg/msg_types.{h,cc} and
// src/include/{encoding,denc}.h at the pinned tags in SPEC.md. The Go code was
// written independently.

// FSID identifies a Ceph cluster.
type FSID [16]byte

// String returns the hyphenated form that Ceph tools print.
func (f FSID) String() string {
	h := hex.EncodeToString(f[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// Identity names one OSDMap: its cluster and epoch.
type Identity struct {
	FSID  FSID
	Epoch uint32
}

// String returns the cluster and epoch for messages.
func (id Identity) String() string { return fmt.Sprintf("%s epoch %d", id.FSID, id.Epoch) }

// Encoding versions of the outer structure. Version 8 added the checksum.
const (
	envelopeVersion = 8
	envelopeCompat  = 7
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// envelope is the part shared by full maps and incrementals: a section with
// the data clients use, a section for OSDs and a checksum.
type envelope struct {
	clientVersion, osdVersion uint8
	client, osd               *reader
}

// open checks the structure and checksum of one encoded map before any of
// its content is interpreted. Each supported version is the highest one that
// can declare itself incompatible with older readers.
func open(field string, data []byte, clientSupported uint8) (envelope, error) {
	r := newReader(field, data)
	version, body := r.section(field, envelopeVersion)
	if r.err() == nil && version < envelopeVersion {
		return envelope{}, unsupported(field, "encoding version %d has no checksum", version)
	}
	if n := r.remaining(); n > 0 {
		return envelope{}, corrupt(field, "%d bytes after the map", n)
	}
	var e envelope
	var clientCompat, osdCompat uint8
	e.clientVersion, clientCompat, e.client = body.header(field + " client data")
	e.osdVersion, osdCompat, e.osd = body.header(field + " OSD data")
	covered := len(data) - body.remaining()
	want := body.u32()
	if err := r.err(); err != nil {
		return envelope{}, err
	}
	// The checksum covers everything around its own four bytes. Ceph seeds
	// the CRC with all ones and does not invert the result.
	sum := crc32.Update(crc32.Checksum(data[:covered], castagnoli), castagnoli, body.b)
	if got := ^sum; got != want {
		return envelope{}, corrupt(field, "checksum %#x, stored %#x", got, want)
	}
	// Only now, so that a damaged version is not reported as a newer release.
	body.require(e.client.field, clientCompat, clientSupported)
	body.require(e.osd.field, osdCompat, osdDataVersion)
	if err := r.err(); err != nil {
		return envelope{}, err
	}
	return e, nil
}

// identity reads the first fields of the client data.
func (e envelope) identity() Identity {
	var id Identity
	copy(id.FSID[:], e.client.bytes(len(id.FSID)))
	id.Epoch = e.client.u32()
	return id
}

// Inspect verifies the checksum of an encoded full map or incremental and
// returns the cluster and epoch stored in it. Use it for a map that arrived
// without them, such as a file. It does not check the rest of the content.
func Inspect(data []byte) (Identity, error) {
	// Both encodings start alike. The higher version covers either one.
	e, err := open("map", data, max(fullVersion, incrementalVersion))
	if err != nil {
		return Identity{}, err
	}
	id := e.identity()
	return id, e.client.err()
}
