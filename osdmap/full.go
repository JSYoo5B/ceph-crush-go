package osdmap

import (
	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// Encoding versions of the inner sections. The pinned releases write client
// data versions 9 and 10 for clients that understand Nautilus or later.
// Version 9 lacks the primary upmaps.
const (
	fullVersion       = 10
	oldestFullVersion = 9
	osdDataVersion    = 12
	oldestOSDData     = 9
)

// OSDLimit is the largest OSD vector accepted from any map. Snapshot.MaxOSD
// is the size of the vector in one map. An incremental can request any
// size in four bytes, so the limit bounds what one update can allocate. The
// default limit of a Ceph monitor is 10000.
const OSDLimit = 1 << 20

// Decode reads a full OSDMap and returns its snapshot. The identity is the
// cluster and epoch the caller received with the bytes.
//
// It returns ErrWrongMap if the content has another identity, ErrCorrupt for
// damaged bytes and an error wrapping crush.ErrUnsupported for encodings,
// features or sizes the library does not support. A map whose decoded values
// contradict each other returns an error wrapping crush.ErrInvalidInput.
func Decode(data []byte, id Identity) (*Snapshot, error) {
	e, err := open("full map", data, fullVersion)
	if err != nil {
		return nil, err
	}
	if e.clientVersion < oldestFullVersion {
		return nil, unsupported("full map", "client data version %d", e.clientVersion)
	}
	if e.osdVersion < oldestOSDData {
		return nil, unsupported("full map", "OSD data version %d", e.osdVersion)
	}
	if got := e.identity(); e.client.err() == nil && got != id {
		return nil, wrongMap(got, id)
	}
	st := state{id: id}
	if err := st.readFull(e); err != nil {
		return nil, err
	}
	return newSnapshot(st)
}

func (st *state) readFull(e envelope) error {
	r := e.client
	r.bytes(16) // created and modified times
	st.pools = readMap(r, 8+sectionHeader, (*reader).pool, (*reader).poolBody)
	st.poolNames = readMap(r, 12, (*reader).pool, (*reader).text)
	r.u32() // highest pool ID used
	st.flags = Flags(r.u32())

	maxOSD := r.u32()
	states, weights := r.u32s(), r.u32s()
	addrs := readList(r, 5, (*reader).addrs)
	st.pgTemp = readMap(r, pgSize+4, (*reader).pg, (*reader).osdList)
	st.primaryTemp = readMap(r, pgSize+4, (*reader).pg, (*reader).osd)
	affinity := r.u32s()

	crushBytes := r.blob()
	st.profiles = readMap(r, 8, (*reader).text, (*reader).stringMap)
	st.upmap = readMap(r, pgSize+4, (*reader).pg, (*reader).osdList)
	st.upmapItems = readMap(r, pgSize+4, (*reader).pg, (*reader).upmapItems)
	r.u32() // CRUSH version
	r.skipSnapIntervals()
	r.skipSnapIntervals()
	r.bytes(16) // times of the last up and in changes
	if e.clientVersion >= 10 {
		st.upmapPrimaries = readMap(r, pgSize+4, (*reader).pg, (*reader).osd)
	}
	if err := r.err(); err != nil {
		return err
	}

	if maxOSD > OSDLimit {
		return unsupported("full map", "%d OSDs exceed the limit of %d", maxOSD, OSDLimit)
	}
	n := int(maxOSD)
	if len(states) != n || len(weights) != n || len(addrs) != n || len(affinity) != 0 && len(affinity) != n {
		return corrupt("full map", "max_osd %d with %d states, %d weights, %d addresses and %d affinities",
			n, len(states), len(weights), len(addrs), len(affinity))
	}
	st.osds = make([]osd, n)
	for i := range st.osds {
		o := osd{state: states[i], weight: weights[i], affinity: defaultAffinity, addrs: addrs[i]}
		if len(affinity) != 0 {
			o.affinity = affinity[i]
		}
		st.osds[i] = o
	}

	st.release = e.fullRelease()
	if err := e.osd.err(); err != nil {
		return err
	}
	st.applyRelease()

	var err error
	st.crush, err = DecodeCRUSH(crushBytes)
	return err
}

// fullRelease reads the OSD data up to the required release, which also
// determines some flags. Everything after it concerns OSDs only.
func (e envelope) fullRelease() Release {
	r := e.osd
	skipAddrs := func() { r.addrs() }
	r.skipList(5, skipAddrs) // heartbeat
	r.skipFixed(1 + 6*4)     // OSD intervals
	r.skipBlocklist()
	r.skipList(5, skipAddrs) // cluster network
	r.u32()                  // cluster snapshot epoch
	r.blob()                 // cluster snapshot name
	r.skipFixed(16)          // OSD UUIDs
	r.skipList(sectionHeader, r.skipSection)
	r.skipList(5, skipAddrs) // heartbeat
	return r.release()
}

// release reads past the fullness ratios and the minimum client release.
func (r *reader) release() Release {
	r.bytes(3 * 4)
	r.u8()
	return Release(r.u8())
}

func (r *reader) skipBlocklist() {
	r.skipList(1+sectionHeader+12+8, func() {
		r.addr()
		r.bytes(8) // expiry
	})
}

func wrongMap(got, want Identity) error {
	return &identityError{got: got, want: want}
}

type identityError struct{ got, want Identity }

func (e *identityError) Error() string {
	return ErrWrongMap.Error() + ": map is " + e.got.String() + ", expected " + e.want.String()
}

func (e *identityError) Unwrap() error { return ErrWrongMap }

// state holds the decoded content of one epoch. A published state is never
// modified: Apply copies the parts an update changes and shares the rest.
type state struct {
	id        Identity
	flags     Flags
	release   Release
	pools     map[placement.PoolID]Pool // without names
	poolNames map[placement.PoolID]string
	profiles  map[string]map[string]string
	osds      []osd
	crush     *crush.Map

	pgTemp         map[placement.PG][]placement.OSD
	primaryTemp    map[placement.PG]placement.OSD
	upmap          map[placement.PG][]placement.OSD
	upmapItems     map[placement.PG][]placement.UpmapItem
	upmapPrimaries map[placement.PG]placement.OSD
}

type osd struct {
	state, weight, affinity uint32
	addrs                   []Addr
}

const defaultAffinity = 0x10000

// applyRelease sets the flags every map with a recent release implies. An
// update can raise the release without listing the flags.
func (st *state) applyRelease() {
	const (
		legacyRequire   = 1<<16 | 1<<17 | 1<<18
		luminous        = 12
		nautilus        = 14
		pgLogHardLimit  = 1 << 22
		recoveryDeletes = FlagRecoveryDeletes
	)
	if st.release >= luminous {
		st.flags = st.flags&^legacyRequire | recoveryDeletes
	}
	if st.release >= nautilus {
		st.flags |= pgLogHardLimit
	}
}
