package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/placement"
	"github.com/JSYoo5B/ceph-testcontainers-go/ceph"
	"github.com/testcontainers/testcontainers-go"
)

// pinnedImages selects the official Ceph image for live comparisons. Always pass
// one to ceph.Run, because its default is a rebuilt image.
var pinnedImages = map[string]string{
	"umbrella": "quay.io/ceph/ceph:v21.2.1@sha256:b50269589f61b5c4ffa23d98b861b1584a1c300d1874599dd408b5f2a96d7244",
	"tentacle": "quay.io/ceph/ceph:v20.2.4@sha256:6bb1c8a42fbc0bf87938946990b65174466997bc11c31eb5a323225a779fd8f9",
	"squid":    "quay.io/ceph/ceph:v19.2.7@sha256:3fc0a79f1c671f0e75be24ba77a4ab32227e5ea080e16dfc0840a1dc6c30bf7e",
}

// nativeRelease is the release a native comparison runs against:
// CEPH_CRUSH_RELEASE, tentacle when unset.
func nativeRelease(t *testing.T) string {
	t.Helper()
	r := os.Getenv("CEPH_CRUSH_RELEASE")
	if r == "" {
		r = "tentacle"
	}
	if _, ok := pinnedImages[r]; !ok {
		t.Fatalf("CEPH_CRUSH_RELEASE=%q: not one of the pinned releases", r)
	}
	return r
}

// nativeEnabled skips a native comparison unless CEPH_CRUSH_NATIVE=1. A
// skipped native comparison is not evidence.
func nativeEnabled(t *testing.T) {
	t.Helper()
	if os.Getenv("CEPH_CRUSH_NATIVE") != "1" {
		t.Skip("native comparison: set CEPH_CRUSH_NATIVE=1 on a Linux Docker host")
	}
}

// liveLayout places six OSDs on three hosts in two racks with two device
// classes, so the MON adds shadow buckets for each class.
var liveLayout = []ceph.OSDConfig{
	{Host: "h0", Rack: "r0", DeviceClass: "ssd"},
	{Host: "h0", Rack: "r0", DeviceClass: "hdd"},
	{Host: "h1", Rack: "r0", DeviceClass: "ssd"},
	{Host: "h1", Rack: "r0", DeviceClass: "hdd"},
	{Host: "h2", Rack: "r1", DeviceClass: "hdd"},
	{Host: "h2", Rack: "r1", DeviceClass: "ssd"},
}

// nativeCluster starts a disposable cluster of the selected release with
// MemStore OSDs at the given CRUSH placements and no initial pools.
func nativeCluster(t *testing.T, ctx context.Context, osds []ceph.OSDConfig) *native {
	t.Helper()
	cfg := ceph.ClusterConfig{}.WithInitialOSDs(osds...).WithPoolDefaults(3, 2)
	storage := ceph.OSDStorage{}.WithObjectStore(ceph.OSDMemStore).WithBlockSize(256 << 20)
	release := nativeRelease(t)
	t.Logf("release %s, image %s", release, pinnedImages[release])
	c, err := ceph.Run(ctx, pinnedImages[release],
		ceph.WithClusterConfig(cfg),
		ceph.WithOSDStorage(storage),
		ceph.WithStartupTimeout(10*time.Minute))
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatalf("start cluster: %v", err)
	}
	control, err := c.ControlContainer(ctx)
	if err != nil {
		t.Fatalf("control container: %v", err)
	}
	return &native{t: t, ctx: ctx, c: c, control: control, release: release}
}

type native struct {
	t       *testing.T
	ctx     context.Context
	c       *ceph.Container
	control testcontainers.Container
	release string
	// maps caches the Cluster of each OSDMap epoch (TestLiveObserved).
	maps map[uint32]*placement.Cluster
}

// ceph runs one Ceph CLI command and fails the test on an error.
func (n *native) ceph(args ...string) []byte {
	n.t.Helper()
	out, err := n.c.Ceph(n.ctx, args...)
	if err != nil {
		n.t.Fatalf("ceph %s: %v", strings.Join(args, " "), err)
	}
	return out
}

// shell runs a bash script in the control container, where the stock tools
// of the pinned image and the cluster's admin configuration are available,
// and returns its standard output.
func (n *native) shell(script string) []byte {
	n.t.Helper()
	res, err := n.c.RunNativeCommand(n.ctx, n.control, ceph.NativeCommand{
		Argv:      []string{"bash", "-ec", script},
		Timeout:   20 * time.Minute,
		MaxStdout: ceph.MaxNativeCommandOutput,
		MaxStderr: 1 << 20,
		Label:     "stock tool",
	})
	if err != nil {
		n.t.Fatalf("stock tool: %v", err)
	}
	if !res.Complete() || res.ExitCode != 0 {
		n.t.Fatalf("stock tool: exit %d timed out %v truncated %v: %s", res.ExitCode, res.TimedOut, res.StdoutTruncated, res.Stderr)
	}
	return res.Stdout
}

// poolID returns the ID of a pool by name.
func (n *native) poolID(name string) placement.PoolID {
	out := n.ceph("osd", "pool", "get", name, "pg_num", "--format", "json")
	var v struct {
		PoolID int64 `json:"pool_id"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		n.t.Fatalf("pool %s: %v", name, err)
	}
	return placement.PoolID(v.PoolID)
}

func pgName(pool placement.PoolID, seed uint32) string {
	return fmt.Sprintf("%d.%x", pool, seed)
}

// upmapPrimary sets the pg-upmap-primary of a PG to the second member of its
// acting set, which the MON accepts (it refuses the entry for erasure-coded
// pools).
func (n *native) upmapPrimary(pool placement.PoolID, seed uint32) {
	var v struct {
		Acting []int32 `json:"acting"`
	}
	if err := json.Unmarshal(n.ceph("pg", "map", pgName(pool, seed), "--format", "json"), &v); err != nil {
		n.t.Fatal(err)
	}
	for _, o := range v.Acting[1:] {
		if o != int32(crush.None) {
			n.ceph("osd", "pg-upmap-primary", pgName(pool, seed), strconv.Itoa(int(o)))
			return
		}
	}
	n.t.Fatalf("PG %s has no second acting member", pgName(pool, seed))
}

// splitSections separates command output at lines beginning with @@.
func splitSections(out []byte) map[string][]byte {
	sections := map[string][]byte{}
	var name string
	for _, line := range bytes.SplitAfter(out, []byte("\n")) {
		if rest, ok := bytes.CutPrefix(line, []byte("@@")); ok {
			name = strings.TrimSpace(string(rest))
			continue
		}
		sections[name] = append(sections[name], line...)
	}
	return sections
}
