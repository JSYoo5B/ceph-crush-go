package integration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/JSYoo5B/ceph-crush-go/osdmap"
	cephmsgr "github.com/JSYoo5B/ceph-msgr-go/ceph"
	"github.com/JSYoo5B/ceph-msgr-go/ceph/mon"
	"github.com/JSYoo5B/ceph-msgr-go/client/osd"
	"github.com/JSYoo5B/ceph-msgr-go/daemon/mgr"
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

// monitorAddrs returns the msgr2 addresses of the MONs. The test host reaches
// them directly over the container network.
func (n *native) monitorAddrs() []string {
	n.t.Helper()
	var d struct {
		Mons []struct {
			Public struct {
				Addrs []struct {
					Type string `json:"type"`
					Addr string `json:"addr"`
				} `json:"addrvec"`
			} `json:"public_addrs"`
		} `json:"mons"`
	}
	if err := json.Unmarshal(n.ceph("mon", "dump", "--format", "json"), &d); err != nil {
		n.t.Fatal(err)
	}
	var out []string
	for _, m := range d.Mons {
		for _, a := range m.Public.Addrs {
			if a.Type == "v2" {
				out = append(out, a.Addr)
			}
		}
	}
	if len(out) == 0 {
		n.t.Fatal("no MON has a msgr2 address")
	}
	return out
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
	return mgr.Options{
		Monitors: n.monitorAddrs(),
		Identity: entity,
		Key:      n.createKey(entity, "mon", "allow *", "osd", "allow *"),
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
