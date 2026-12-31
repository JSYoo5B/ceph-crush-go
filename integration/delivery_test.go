package integration

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/integration/convert"
	"github.com/JSYoo5B/ceph-crush-go/osdmap"
	"github.com/JSYoo5B/ceph-crush-go/placement"
	cephmsgr "github.com/JSYoo5B/ceph-msgr-go/ceph"
	"github.com/JSYoo5B/ceph-msgr-go/client/control"
	"github.com/JSYoo5B/ceph-msgr-go/client/osd"
	"github.com/JSYoo5B/ceph-msgr-go/daemon/mgr"
	"github.com/JSYoo5B/ceph-testcontainers-go/ceph"
	"github.com/JSYoo5B/ceph-testcontainers-go/fault"
)

// TestLiveMapDelivery follows a cluster through the maps ceph-msgr-go
// delivers. Container identity and bytes go straight to osdmap. Every epoch is
// compared with the stock full map, dump and placement of that epoch. After
// each change the current snapshot is also compared with the MON and librados.
//
// The maps arrive over a MGR session. TestLiveClientMapDelivery covers what a
// client session receives.
func TestLiveMapDelivery(t *testing.T) {
	nativeEnabled(t)
	n := nativeCluster(t, t.Context(), liveLayout)
	options := n.mgrOptions()
	if !n.release.MGRSessions {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		d, err := mgr.Dial(ctx, options)
		if err == nil {
			_ = d.Close()
			t.Fatal("ceph-msgr-go now opens MGR sessions to " + n.release.Name + ": set mgr_sessions and verify delivery")
		}
		if !errors.Is(err, cephmsgr.ErrRelease) {
			t.Fatalf("open MON session: %v", err)
		}
		t.Skipf("delivery is unverified on %s: ceph-msgr-go refuses MGR sessions: %v", n.release.Name, err)
	}

	f := &follower{native: n, feed: openFeed(t, options, 0), incrementals: map[uint32]delivery{}}
	f.checkpoint("initial full map")

	n.ceph("osd", "set-require-min-compat-client", "squid", "--yes-i-really-mean-it")
	n.ceph("osd", "erasure-code-profile", "set", "ec21", "k=2", "m=1", "crush-failure-domain=host")
	n.ceph("osd", "erasure-code-profile", "set", "ec21map", "k=2", "m=1", "mapping=_DD", "crush-failure-domain=host")
	for _, p := range [][]string{
		{"rep", "16", "16", "replicated"},
		{"doomed", "4", "4", "replicated"},
		{"ec", "8", "8", "erasure", "ec21"},
		{"ecopt", "8", "8", "erasure", "ec21"},
		{"ecmap", "8", "8", "erasure", "ec21map"},
	} {
		n.ceph(append([]string{"osd", "pool", "create"}, p...)...)
		n.ceph("osd", "pool", "set", p[0], "pg_autoscale_mode", "off")
	}
	n.ceph("osd", "pool", "set", "ecopt", "allow_ec_optimizations", "true")
	n.ceph("osd", "pool", "set", "ecmap", "allow_ec_optimizations", "true")
	n.waitClean()
	f.checkpoint("pools created")

	lease, err := fault.Pause(t.Context(), n.c, n.osd(5))
	t.Cleanup(func() { _ = lease.Resume(context.Background()) })
	if err != nil {
		t.Fatalf("freeze osd.5: %v", err)
	}
	n.osdUpIs(5, false)
	f.checkpoint("osd.5 down")
	if err := lease.Resume(t.Context()); err != nil {
		t.Fatalf("resume osd.5: %v", err)
	}
	n.osdUpIs(5, true)
	n.waitClean()
	f.checkpoint("osd.5 recovered")

	n.ceph("osd", "pool", "set", "rep", "pg_num", "24")
	n.ceph("osd", "pool", "set", "ec", "pg_num", "12")
	f.waitPGNum("rep", 24)
	f.waitPGNum("ec", 12)
	n.waitClean()
	f.checkpoint("PGs split")

	n.ceph("config", "set", "mon", "mon_allow_pool_delete", "true")
	n.ceph("osd", "pool", "delete", "doomed", "doomed", "--yes-i-really-really-mean-it")
	n.waitClean()
	f.checkpoint("pool deleted")

	t.Run("identity", f.checkIdentity)
	t.Run("missing epoch", func(t *testing.T) { f.checkGapRecovery(t, options) })
}

// TestLiveClientMapDelivery checks the re-encoded maps the MON sends to a
// client. A named snapshot forces a pool update between two full maps.
func TestLiveClientMapDelivery(t *testing.T) {
	nativeEnabled(t)
	n := nativeCluster(t, t.Context(), liveLayout)
	n.ceph("osd", "set-require-min-compat-client", "luminous", "--yes-i-really-mean-it")
	n.ceph("osd", "pool", "create", "rep", "8", "8", "replicated")
	n.ceph("osd", "erasure-code-profile", "set", "ec21", "k=2", "m=1", "crush-failure-domain=host")
	n.ceph("osd", "pool", "create", "ec", "8", "8", "erasure", "ec21")
	n.waitClean()

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	addrs, routes := n.monitorRoutes()
	c, err := control.Dial(ctx, control.Options{
		Monitors:    addrs,
		DialContext: routes.dial,
		Identity:    "client.mapfeed",
		Key:         n.createKey("client.mapfeed", "mon", "allow r"),
	})
	if err != nil {
		t.Fatalf("client session: %v", err)
	}
	defer func() { _ = c.Close() }()
	request := func(q osd.MapRequest) []delivery {
		t.Helper()
		batch, err := osd.RequestMaps(ctx, c, q)
		if err != nil {
			t.Fatalf("request %+v: %v", q, err)
		}
		return deliveries(batch)
	}
	latest := func() delivery {
		t.Helper()
		maps := request(osd.MapRequest{})
		if len(maps) != 1 || !maps[0].full {
			t.Fatalf("got %d maps, want one full map", len(maps))
		}
		return maps[0]
	}
	decode := func(d delivery) *osdmap.Snapshot {
		t.Helper()
		s, err := osdmap.Decode(d.data, d.id)
		if err != nil {
			t.Fatalf("client full map %v: %v", d.id, err)
		}
		n.compareClientMap(s, d.data)
		return s
	}

	s := decode(latest())
	n.ceph("osd", "pg-upmap", pgName(n.poolID("rep"), 1), "0", "2", "4")
	n.ceph("osd", "pool", "mksnap", "rep", "check")
	want := decode(latest())
	if want.Identity().Epoch <= s.Identity().Epoch {
		t.Fatal("pool snapshot did not advance the epoch")
	}
	p, ok := want.PoolByName("rep")
	if !ok || len(p.Snaps) != 1 || p.Snaps[0].Name != "check" {
		t.Fatal("latest map lacks the new pool snapshot")
	}
	t.Logf("applying client updates from epoch %d to %d", s.Identity().Epoch, want.Identity().Epoch)
	for s.Identity().Epoch < want.Identity().Epoch {
		q := osd.MapRequest{IncrementalFirst: s.Identity().Epoch + 1, IncrementalLast: want.Identity().Epoch}
		maps := request(q)
		if len(maps) == 0 {
			t.Fatalf("no updates for %+v", q)
		}
		for _, d := range maps {
			if d.full {
				t.Fatalf("expected an incremental, got full map %v", d.id)
			}
			s, err = s.Apply(d.data, d.id)
			if err != nil {
				t.Fatalf("client update %v: %v", d.id, err)
			}
		}
	}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("client updates differ from full map %v", want.Identity())
	}

	if n.release.ECOptimizations {
		n.ceph("osd", "pool", "set", "ec", "allow_ec_optimizations", "true")
		d := latest()
		if got, err := osdmap.Decode(d.data, d.id); got != nil || !errors.Is(err, crush.ErrUnsupported) {
			t.Fatalf("optimized EC without non-primary shards: got %v, %v", got, err)
		}
	}
}

// compareClientMap checks the client view against the stored map of the
// same epoch. The MON chooses the pool encoding per session.
func (n *native) compareClientMap(s *osdmap.Snapshot, raw []byte) {
	t := n.t
	t.Helper()
	epoch := s.Identity().Epoch
	var dump stockDump
	if err := json.Unmarshal(n.ceph("osd", "dump", fmt.Sprint(epoch), "--format", "json"), &dump); err != nil {
		t.Fatal(err)
	}
	if dump.Epoch != epoch || parseFSID(t, dump.FSID) != s.Identity().FSID {
		t.Fatalf("client map %v differs from dump %s epoch %d", s.Identity(), dump.FSID, dump.Epoch)
	}
	dump.clientPools = true
	compareDump(t, epoch, s, dump, raw)
	pgs := n.shell(pgDumpScript + fmt.Sprintf(`
ceph osd getmap %d -o /tmp/client.bin >/dev/null 2>&1
dump_pgs %s /tmp/client.bin
`, epoch, n.release.Name))
	comparePGDump(t, s.Placement(), livePoolSpec(s).Pools, pgs)
	comparePrimaries(t, s, dump, pgs)
}

// follower holds the snapshot reached through delivered maps.
type follower struct {
	*native
	feed         *mapFeed
	current      *osdmap.Snapshot
	incrementals map[uint32]delivery
	history      []*osdmap.Snapshot // every snapshot, in epoch order
	unverified   []*osdmap.Snapshot
	fulls        []delivery
}

// follow applies delivered maps until the snapshot reaches an epoch.
func (f *follower) follow(epoch uint32) {
	t := f.t
	t.Helper()
	for f.current == nil || f.current.Identity().Epoch < epoch {
		for _, d := range f.feed.next() {
			var next *osdmap.Snapshot
			var err error
			if d.full {
				next, err = osdmap.Decode(d.data, d.id)
				f.fulls = append(f.fulls, d)
			} else {
				next, err = f.current.Apply(d.data, d.id)
				f.incrementals[d.id.Epoch] = d
			}
			if err != nil {
				t.Fatalf("delivered map of %v (full %v): %v", d.id, d.full, err)
			}
			if next.Identity() != d.id {
				t.Fatalf("snapshot is %v, container says %v", next.Identity(), d.id)
			}
			f.current = next
			f.history = append(f.history, next)
			f.unverified = append(f.unverified, next)
		}
	}
}

// checkpoint follows the cluster to its current epoch and compares every
// epoch since the last checkpoint. It starts over with the newer epoch when
// the MON advances during the comparison with live answers.
func (f *follower) checkpoint(label string) {
	f.t.Helper()
	for range 8 {
		f.follow(f.currentEpoch())
		f.compareDelivered(label)
		held := false
		f.t.Run(label+"/live", func(t *testing.T) {
			held = len(f.current.PoolIDs()) == 0 || f.compareMON(t, f.current.Placement(), livePoolSpec(f.current))
		})
		if held || f.t.Failed() {
			return
		}
		time.Sleep(5 * time.Second)
	}
	f.t.Fatalf("%s: the MON epoch did not hold still for one comparison", label)
}

// livePoolSpec lists the pools and PG counts for a stock comparison.
func livePoolSpec(s *osdmap.Snapshot) placement.Spec {
	var spec placement.Spec
	for _, id := range s.PoolIDs() {
		p, _ := s.Pool(id)
		spec.Pools = append(spec.Pools, p.Pool)
	}
	return spec
}

// compareDelivered compares the snapshots since the last comparison with the
// stock maps of their epochs.
func (f *follower) compareDelivered(label string) {
	const perCommand = 16 // keeps the output within the fixture's limit
	for batch := range slices.Chunk(f.unverified, perCommand) {
		var epochs strings.Builder
		for _, s := range batch {
			fmt.Fprintf(&epochs, " %d", s.Identity().Epoch)
		}
		stock := splitSections(f.shell(`for e in` + epochs.String() + `; do
  ceph osd getmap $e -o /tmp/delivered.bin 2>/dev/null
  echo "@@full $e"; base64 -w0 /tmp/delivered.bin; echo
  echo "@@dump $e"; ceph osd dump $e --format json 2>/dev/null; echo
  echo "@@pgs $e"; osdmaptool /tmp/delivered.bin --test-map-pgs-dump-all 2>/dev/null | grep ' raw (' || true
done`))
		for _, s := range batch {
			epoch := s.Identity().Epoch
			f.t.Run(fmt.Sprintf("%s/epoch %d", label, epoch), func(t *testing.T) {
				f.compareStock(t, s, stock)
			})
		}
	}
	if n := len(f.unverified); n > 0 {
		f.t.Logf("%s: %d delivered epochs up to %d compared", label, n, f.current.Identity().Epoch)
	}
	f.unverified, f.fulls = nil, nil
}

func (f *follower) compareStock(t *testing.T, s *osdmap.Snapshot, stock map[string][]byte) {
	epoch := s.Identity().Epoch
	section := func(name string) []byte { return bytes.TrimSpace(stock[fmt.Sprintf("%s %d", name, epoch)]) }
	raw, err := base64.StdEncoding.DecodeString(string(section("full")))
	if err != nil {
		t.Fatal(err)
	}
	var dump stockDump
	if err := json.Unmarshal(section("dump"), &dump); err != nil {
		t.Fatalf("osd dump: %v", err)
	}
	if want := (osdmap.Identity{FSID: parseFSID(t, dump.FSID), Epoch: epoch}); s.Identity() != want {
		t.Fatalf("snapshot is %v, the MON says %v", s.Identity(), want)
	}
	for _, d := range f.fulls {
		if d.id.Epoch == epoch && !bytes.Equal(d.data, raw) {
			t.Error("the delivered full map differs from the stored one")
		}
	}
	full, err := osdmap.Decode(raw, s.Identity())
	if err != nil {
		t.Fatalf("stock full map: %v", err)
	}
	if !reflect.DeepEqual(s, full) {
		t.Error("the snapshot differs from the stock full map")
	}
	compareDump(t, epoch, s, dump, raw)
	if len(s.PoolIDs()) > 0 {
		comparePGDump(t, s.Placement(), livePoolSpec(s).Pools, section("pgs"))
		comparePrimaries(t, s, dump, section("pgs"))
	}
}

// comparePrimaries checks where a client would send a request for each PG:
// the acting primary, its msgr2 address and, for erasure coding, its shard.
// The shard is the primary's position in the acting set osdmaptool prints.
func comparePrimaries(t *testing.T, s *osdmap.Snapshot, dump stockDump, pgs []byte) {
	t.Helper()
	stockAddr := map[placement.OSD]netip.AddrPort{}
	for _, o := range dump.OSDs {
		for _, a := range o.Public.Addrs {
			if a.Type == "v2" {
				stockAddr[placement.OSD(o.ID)] = netip.MustParseAddrPort(a.Addr)
			}
		}
	}
	targets, shards := 0, 0
	for line := range strings.Lines(string(pgs)) {
		m := pgDumpLine.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("unparsed line %q", line)
		}
		pg, err := convert.PGID(m[1])
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.Placement().Map(pg)
		if err != nil {
			t.Fatal(err)
		}
		if got.ActingPrimary == placement.NoOSD {
			continue // comparePGDump checks that stock has none either
		}
		pool, _ := s.Pool(pg.Pool)
		want := placement.NoShard
		if pool.Type == placement.Erasure {
			want = placement.Shard(slices.Index(parseSet(t, m[6]), got.ActingPrimary))
			shards++
		}
		if got.PrimaryShard != want {
			t.Errorf("PG %s: primary shard %d, want %d", m[1], got.PrimaryShard, want)
		}
		target, _ := s.OSD(got.ActingPrimary)
		i := slices.IndexFunc(target.Addrs, func(a osdmap.Addr) bool { return a.Type == osdmap.AddrMsgr2 })
		if i < 0 || target.Addrs[i].AddrPort != stockAddr[got.ActingPrimary] {
			t.Errorf("PG %s: osd.%d has addresses %v, want %v", m[1], got.ActingPrimary, target.Addrs, stockAddr[got.ActingPrimary])
		}
		targets++
	}
	t.Logf("%d request targets compared, %d with a shard", targets, shards)
}

// checkIdentity offers delivered maps under a wrong identity.
func (f *follower) checkIdentity(t *testing.T) {
	base, last := f.baseBeforeLast(t)
	next, following := f.incrementals[base.Identity().Epoch+1], f.incrementals[base.Identity().Epoch+2]
	otherCluster := next.id
	otherCluster.FSID[0] ^= 1
	for _, c := range []struct {
		name string
		data []byte
		id   osdmap.Identity
		want error
	}{
		{"another cluster", next.data, otherCluster, osdmap.ErrWrongMap},
		{"content of a later epoch", following.data, next.id, osdmap.ErrWrongMap},
		{"already covered", next.data, base.Identity(), osdmap.ErrStale},
	} {
		if s, err := base.Apply(c.data, c.id); s != nil || !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
	if s, err := last.Apply(next.data, next.id); s != nil || !errors.Is(err, osdmap.ErrStale) {
		t.Errorf("update from before the snapshot: %v", err)
	}
}

// baseBeforeLast returns the current snapshot and one that is three updates
// older.
func (f *follower) baseBeforeLast(t *testing.T) (base, last *osdmap.Snapshot) {
	t.Helper()
	const updates = 3
	if len(f.history) <= updates {
		t.Fatalf("only %d snapshots", len(f.history))
	}
	return f.history[len(f.history)-1-updates], f.current
}

// checkGapRecovery drops one delivered update and recovers in the two ways a
// client can: by fetching the missing epochs and by fetching a full map.
func (f *follower) checkGapRecovery(t *testing.T, options mgr.Options) {
	base, last := f.baseBeforeLast(t)
	missing := base.Identity().Epoch + 1
	later := f.incrementals[missing+1]
	if s, err := base.Apply(later.data, later.id); s != nil || !errors.Is(err, osdmap.ErrGap) {
		t.Fatalf("epoch %d on %d: got %v, want ErrGap", later.id.Epoch, base.Identity().Epoch, err)
	}

	t.Run("fetch missing epochs", func(t *testing.T) {
		s, feed := base, openFeed(t, options, missing)
		for s.Identity().Epoch < last.Identity().Epoch {
			for _, d := range feed.next() {
				if d.full {
					t.Fatalf("got a full map of epoch %d, want updates from %d", d.id.Epoch, missing)
				}
				next, err := s.Apply(d.data, d.id)
				if err != nil {
					t.Fatalf("epoch %d on %d: %v", d.id.Epoch, s.Identity().Epoch, err)
				}
				s = next
				if s.Identity() == last.Identity() && !reflect.DeepEqual(s, last) {
					t.Errorf("epoch %d differs after the recovery", s.Identity().Epoch)
				}
			}
		}
		t.Logf("recovered from epoch %d to %d", base.Identity().Epoch, s.Identity().Epoch)
	})
	t.Run("fetch a full map", func(t *testing.T) {
		got := openFeed(t, options, 0).next()
		if len(got) == 0 || !got[0].full || got[0].id.Epoch < last.Identity().Epoch {
			t.Fatalf("got %d maps, want a full map of epoch %d or later first", len(got), last.Identity().Epoch)
		}
		s, err := osdmap.Decode(got[0].data, got[0].id)
		if err != nil {
			t.Fatal(err)
		}
		if s.Identity() == last.Identity() && !reflect.DeepEqual(s, last) {
			t.Error("the full map differs from the snapshot reached by updates")
		}
		t.Logf("replaced epoch %d with %d", base.Identity().Epoch, s.Identity().Epoch)
	})
}

// waitPGNum waits until the MGR has raised a pool's PG count.
func (f *follower) waitPGNum(pool string, want uint32) {
	f.t.Helper()
	for range 90 {
		f.follow(f.currentEpoch())
		if p, ok := f.current.PoolByName(pool); ok && p.PGNum == want {
			return
		}
		time.Sleep(2 * time.Second)
	}
	f.t.Fatalf("pool %s did not reach %d PGs", pool, want)
}

// waitClean waits until every PG is active and clean.
func (n *native) waitClean() {
	n.t.Helper()
	var states []struct {
		Name string `json:"name"`
		Num  int    `json:"num"`
	}
	for range 90 {
		var v struct {
			Summary struct {
				States json.RawMessage `json:"num_pg_by_state"`
			} `json:"pg_summary"`
		}
		if err := json.Unmarshal(n.ceph("pg", "stat", "--format", "json"), &v); err != nil {
			n.t.Fatal(err)
		}
		states = nil
		if err := json.Unmarshal(v.Summary.States, &states); err != nil {
			n.t.Fatal(err)
		}
		if len(states) == 1 && states[0].Name == "active+clean" {
			return
		}
		time.Sleep(2 * time.Second)
	}
	n.t.Fatalf("PGs did not become clean: %v", states)
}

// osd returns the container of an OSD.
func (n *native) osd(id int) *ceph.OSDContainer {
	n.t.Helper()
	osds, err := n.c.OSDs(n.ctx)
	if err != nil {
		n.t.Fatal(err)
	}
	for _, o := range osds {
		if int(o.ID) == id {
			return o
		}
	}
	n.t.Fatalf("no osd.%d", id)
	return nil
}
