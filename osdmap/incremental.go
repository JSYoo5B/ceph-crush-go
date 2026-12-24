package osdmap

import (
	"maps"
	"slices"

	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// The pinned releases write client data versions 8 and 9 for clients that
// understand Nautilus or later. Version 8 lacks the primary upmaps.
const (
	incrementalVersion       = 9
	oldestIncrementalVersion = 8
)

// OSD state bits that updates change.
const (
	osdExists  = 1 << 0
	osdUp      = 1 << 1
	osdAutoOut = 1 << 2
	osdNew     = 1 << 3
	osdStop    = 1 << 12
)

// Apply reads the incremental that leads to the next epoch and returns the
// snapshot of that epoch. The identity is the cluster and epoch the caller
// received with the bytes. The receiver does not change and stays usable.
//
// The identity is compared with the receiver first, without reading data:
// another cluster returns ErrWrongMap, an epoch the receiver covers returns
// ErrStale and one beyond the next returns ErrGap. The content is then
// checked as for Decode. An update that refers to an OSD outside the map
// returns ErrCorrupt.
func (s *Snapshot) Apply(data []byte, id Identity) (*Snapshot, error) {
	switch {
	case id.FSID != s.st.id.FSID:
		return nil, wrongMap(id, Identity{FSID: s.st.id.FSID, Epoch: id.Epoch})
	case id.Epoch <= s.st.id.Epoch:
		return nil, &epochError{ErrStale, s.st.id.Epoch, id.Epoch}
	case id.Epoch-s.st.id.Epoch > 1:
		return nil, &epochError{ErrGap, s.st.id.Epoch, id.Epoch}
	}
	e, err := open("incremental", data, incrementalVersion)
	if err != nil {
		return nil, err
	}
	if e.clientVersion < oldestIncrementalVersion {
		return nil, unsupported("incremental", "client data version %d", e.clientVersion)
	}
	if e.osdVersion < oldestOSDData {
		return nil, unsupported("incremental", "OSD data version %d", e.osdVersion)
	}
	if got := e.identity(); e.client.err() == nil && got != id {
		return nil, wrongMap(got, id)
	}
	u := readUpdate(e)
	if err := e.client.err(); err != nil {
		return nil, err
	}
	if len(u.full) > 0 {
		return Decode(u.full, id)
	}
	st := s.st
	st.id = id
	if err := st.update(u); err != nil {
		return nil, err
	}
	return newSnapshot(st)
}

type epochError struct {
	kind         error
	have, update uint32
}

func (e *epochError) Error() string {
	return e.kind.Error() + ": snapshot is at epoch " + utoa(e.have) + ", update leads to " + utoa(e.update)
}

func (e *epochError) Unwrap() error { return e.kind }

// update lists the changes of one incremental in the order they are stored.
type update struct {
	flags       int32 // negative when unchanged
	full, crush []byte
	maxOSD      int32 // negative when unchanged

	pools     map[placement.PoolID]Pool
	poolNames map[placement.PoolID]string
	oldPools  []placement.PoolID

	up       map[placement.OSD][]Addr
	state    map[placement.OSD]uint32
	weight   map[placement.OSD]uint32
	affinity map[placement.OSD]uint32

	pgTemp      map[placement.PG][]placement.OSD
	primaryTemp map[placement.PG]placement.OSD

	profiles    map[string]map[string]string
	oldProfiles []string

	upmap             map[placement.PG][]placement.OSD
	oldUpmap          []placement.PG
	upmapItems        map[placement.PG][]placement.UpmapItem
	oldUpmapItems     []placement.PG
	upmapPrimaries    map[placement.PG]placement.OSD
	oldUpmapPrimaries []placement.PG

	release Release
}

func readUpdate(e envelope) update {
	r := e.client
	var u update
	r.bytes(8) // modified time
	r.i64()    // highest pool ID used
	u.flags = r.i32()
	u.full, u.crush = r.blob(), r.blob()
	u.maxOSD = r.i32()
	u.pools = readMap(r, 8+sectionHeader, (*reader).pool, (*reader).poolBody)
	u.poolNames = readMap(r, 12, (*reader).pool, (*reader).text)
	u.oldPools = readList(r, 8, (*reader).pool)
	u.up = readMap(r, 9, (*reader).osd, (*reader).addrs)
	u.state = readMap(r, 8, (*reader).osd, (*reader).u32)
	u.weight = readMap(r, 8, (*reader).osd, (*reader).u32)
	u.pgTemp = readMap(r, pgSize+4, (*reader).pg, (*reader).osdList)
	u.primaryTemp = readMap(r, pgSize+4, (*reader).pg, (*reader).osd)
	u.affinity = readMap(r, 8, (*reader).osd, (*reader).u32)
	u.profiles = readMap(r, 8, (*reader).text, (*reader).stringMap)
	u.oldProfiles = readList(r, 4, (*reader).text)
	u.upmap = readMap(r, pgSize+4, (*reader).pg, (*reader).osdList)
	u.oldUpmap = readList(r, pgSize, (*reader).pg)
	u.upmapItems = readMap(r, pgSize+4, (*reader).pg, (*reader).upmapItems)
	u.oldUpmapItems = readList(r, pgSize, (*reader).pg)
	r.skipSnapIntervals()
	r.skipSnapIntervals()
	r.bytes(16) // times of the last up and in changes
	if e.clientVersion >= 9 {
		u.upmapPrimaries = readMap(r, pgSize+4, (*reader).pg, (*reader).osd)
		u.oldUpmapPrimaries = readList(r, pgSize, (*reader).pg)
	}

	// The OSD data matters only for the required release.
	r = e.osd
	skipAddrMap := func() {
		r.skipList(9, func() { r.u32(); r.addrs() })
	}
	skipAddrMap()   // heartbeat
	r.skipFixed(8)  // up_thru
	r.skipFixed(12) // last clean intervals
	r.skipFixed(8)  // lost epochs
	r.skipBlocklist()
	r.skipList(1+sectionHeader+12, func() { r.addr() })
	skipAddrMap()   // cluster network
	r.blob()        // cluster snapshot name
	r.skipFixed(20) // OSD UUIDs
	r.skipList(4+sectionHeader, func() { r.u32(); r.skipSection() })
	skipAddrMap() // heartbeat
	r.u64()       // encoding features
	u.release = r.release()
	return u
}

// update applies u to a copy of the previous state. The order of the steps
// decides the outcome when one update touches a value twice, for example an
// OSD that is removed and added again.
func (st *state) update(u update) error {
	if u.flags >= 0 {
		st.flags = Flags(u.flags)
	}
	if u.maxOSD > MaxOSDs {
		return unsupported("incremental", "%d OSDs exceed the limit of %d", u.maxOSD, MaxOSDs)
	}
	st.pools = merged(st.pools, u.pools, u.oldPools)
	st.poolNames = merged(st.poolNames, u.poolNames, u.oldPools)
	// Unlike the other tables, a profile removed and added is kept.
	st.profiles = merged(merged(st.profiles, nil, u.oldProfiles), u.profiles, nil)
	if err := st.updateOSDs(u); err != nil {
		return err
	}

	st.pgTemp = mergedUnless(st.pgTemp, u.pgTemp, func(set []placement.OSD) bool { return len(set) == 0 })
	st.primaryTemp = mergedUnless(st.primaryTemp, u.primaryTemp, func(o placement.OSD) bool { return o == -1 })
	st.upmap = merged(st.upmap, u.upmap, u.oldUpmap)
	st.upmapItems = merged(st.upmapItems, u.upmapItems, u.oldUpmapItems)
	st.upmapPrimaries = merged(st.upmapPrimaries, u.upmapPrimaries, u.oldUpmapPrimaries)

	if int8(u.release) >= 0 {
		st.release = u.release
		st.applyRelease()
	}
	if len(u.crush) > 0 {
		m, err := DecodeCRUSH(u.crush)
		if err != nil {
			return err
		}
		st.crush = m
	}
	return nil
}

func (st *state) updateOSDs(u update) error {
	if u.maxOSD < 0 && len(u.weight)+len(u.affinity)+len(u.state)+len(u.up) == 0 {
		return nil
	}
	n := len(st.osds)
	if u.maxOSD >= 0 {
		n = int(u.maxOSD)
	}
	osds := make([]osd, n)
	for i := copy(osds, st.osds); i < n; i++ {
		osds[i].affinity = defaultAffinity
	}
	st.osds = osds
	for _, ids := range [][]placement.OSD{keys(u.weight), keys(u.affinity), keys(u.state), keys(u.up)} {
		for _, id := range ids {
			if id < 0 || int(id) >= n {
				return corrupt("incremental", "change of osd.%d with max_osd %d", id, n)
			}
		}
	}

	for id, w := range u.weight {
		o := &osds[id]
		o.weight = w
		if w != 0 {
			o.state = o.state&^(osdAutoOut|osdNew) | osdExists
		}
	}
	for id, a := range u.affinity {
		osds[id].affinity = a
	}
	for id, change := range u.state {
		o := &osds[id]
		if change == 0 {
			change = osdUp
		}
		if o.state&change&osdExists != 0 {
			// Removal keeps the in-weight, which CRUSH continues to use.
			*o = osd{weight: o.weight, affinity: defaultAffinity}
			continue
		}
		o.state ^= change
	}
	for id, addrs := range u.up {
		o := &osds[id]
		o.state = o.state&^osdStop | osdExists | osdUp
		o.addrs = addrs
	}
	return nil
}

func keys[K comparable, V any](m map[K]V) []K { return slices.Collect(maps.Keys(m)) }

// merged returns old with the additions and then the removals applied. It
// returns old itself when nothing changes and never modifies it.
func merged[K comparable, V any](old, add map[K]V, remove []K) map[K]V {
	if len(add) == 0 && len(remove) == 0 {
		return old
	}
	out := make(map[K]V, len(old)+len(add))
	maps.Copy(out, old)
	maps.Copy(out, add)
	for _, k := range remove {
		delete(out, k)
	}
	if len(out) == 0 {
		return nil // as readMap returns an empty table
	}
	return out
}

// mergedUnless is merged for tables that mark a removal by a special value.
func mergedUnless[K comparable, V any](old, change map[K]V, removed func(V) bool) map[K]V {
	var remove []K
	for k, v := range change {
		if removed(v) {
			remove = append(remove, k)
		}
	}
	return merged(old, change, remove)
}
