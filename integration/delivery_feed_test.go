package integration

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/JSYoo5B/ceph-crush-go/osdmap"
	cephmsgr "github.com/JSYoo5B/ceph-msgr-go/ceph"
	"github.com/JSYoo5B/ceph-msgr-go/ceph/mon"
	"github.com/JSYoo5B/ceph-msgr-go/client/osd"
	"github.com/JSYoo5B/ceph-msgr-go/daemon/mgr"
	"github.com/JSYoo5B/ceph-testcontainers-go/ceph"
)

// delivery is one map as ceph-msgr-go handed it over: the identity of the
// container and the bytes inside, untouched.
type delivery struct {
	id   osdmap.Identity
	full bool
	data []byte
}

// deliveries lists the maps of a batch in the order they apply.
func deliveries(batch osd.MapBatch) []delivery {
	var out []delivery
	for _, m := range batch.FullMaps {
		out = append(out, delivery{osdmap.Identity{FSID: osdmap.FSID(batch.FSID), Epoch: m.Epoch}, true, m.Data})
	}
	for _, m := range batch.IncrementalMaps {
		out = append(out, delivery{osdmap.Identity{FSID: osdmap.FSID(batch.FSID), Epoch: m.Epoch}, false, m.Data})
	}
	return out
}

// The MON checks its advertised address during Messenger identification.
// Keep that address in the session and use Docker's published port only
// for TCP, so the test host need not route the container network.
type monitorRoutes map[string]string

func (r monitorRoutes) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if endpoint, ok := r[addr]; ok {
		addr = endpoint
	}
	return (&net.Dialer{}).DialContext(ctx, network, addr)
}

func (n *native) monitorRoutes() ([]string, monitorRoutes) {
	n.t.Helper()
	mons, err := n.c.Monitors(n.ctx)
	if err != nil {
		n.t.Fatal(err)
	}
	byName := make(map[string]*ceph.MonitorContainer)
	for _, mon := range mons {
		byName[mon.DaemonName] = mon
	}
	observer, err := ceph.Observe(n.c)
	if err != nil {
		n.t.Fatal(err)
	}
	addresses, err := observer.DaemonAddresses(n.ctx)
	if err != nil {
		n.t.Fatal(err)
	}
	var out []string
	routes := monitorRoutes{}
	for _, m := range addresses.Monitors {
		mon := byName[m.Name]
		if mon == nil {
			n.t.Fatalf("no container for mon.%s", m.Name)
		}
		for _, a := range m.Addrs {
			if a.Type != "v2" {
				continue
			}
			_, port, err := net.SplitHostPort(a.Addr)
			if err != nil {
				n.t.Fatal(err)
			}
			endpoint, err := mon.PortEndpoint(n.ctx, port+"/tcp", "")
			if err != nil {
				n.t.Fatal(err)
			}
			routes[a.Addr] = endpoint
			out = append(out, a.Addr)
		}
	}
	if len(out) == 0 {
		n.t.Fatal("no MON has a published msgr2 address")
	}
	return out, routes
}

// createKey creates a CephX identity and returns its secret.
func (n *native) createKey(entity string, caps ...string) cephmsgr.Key {
	n.t.Helper()
	args := append([]string{"auth", "get-or-create", entity}, caps...)
	var keys []struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(n.ceph(append(args, "--format", "json")...), &keys); err != nil || len(keys) != 1 {
		n.t.Fatalf("create %s: %d keys, %v", entity, len(keys), err)
	}
	key, err := cephmsgr.ParseKey(keys[0].Key)
	if err != nil {
		n.t.Fatal(err)
	}
	return key
}

// mapFeed receives OSDMaps over one MON session of a MGR identity. That
// session negotiates every feature that selects an OSDMap encoding, so the
// MON sends the maps as it stores them. The feed sends no beacon, so the
// cluster does not count it as a MGR.
type mapFeed struct {
	t       *testing.T
	session *mgr.MonitorSession
}

// mgrOptions prepares the MGR identity that map feeds use.
func (n *native) mgrOptions() mgr.Options {
	n.t.Helper()
	const entity = "mgr.mapfeed"
	addrs, routes := n.monitorRoutes()
	return mgr.Options{
		Monitors:    addrs,
		DialContext: routes.dial,
		Identity:    entity,
		Key:         n.createKey(entity, "mon", "allow *", "osd", "allow *"),
	}
}

// openFeed subscribes to maps from an epoch, or to the latest full map and
// everything after it when start is zero. A MON does not repeat epochs within
// a session, so fetching a missing one needs another feed.
func openFeed(t *testing.T, options mgr.Options, start uint32) *mapFeed {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	d, err := mgr.Dial(ctx, options)
	if err != nil {
		t.Fatalf("open MON session: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	session, err := d.Monitor(ctx)
	if err != nil {
		t.Fatalf("MON session: %v", err)
	}
	if err := session.Subscribe(ctx, []mon.SubscribeItem{{What: "osdmap", Start: uint64(start)}}); err != nil {
		t.Fatalf("subscribe to OSDMaps: %v", err)
	}
	return &mapFeed{t: t, session: session}
}

// next waits for the next batch of maps.
func (f *mapFeed) next() []delivery {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.t.Context(), time.Minute)
	defer cancel()
	for {
		m, err := f.session.Next(ctx)
		if err != nil {
			f.t.Fatalf("wait for OSDMaps: %v", err)
		}
		if m.OSDMap != nil {
			return deliveries(*m.OSDMap)
		}
	}
}
