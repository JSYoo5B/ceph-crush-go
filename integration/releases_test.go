package integration

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/osdmap"
)

// releases.json is the only place that lists the comparison releases. The
// native workflow reads it through tools/native_matrix.sh.
//
//go:embed releases.json
var releasesJSON []byte

// defaultRelease is the release of a live comparison without CEPH_TEST_IMAGE.
const defaultRelease = "tentacle"

// cephRelease describes one pinned release and what the comparisons can
// use on it. Test a feature field instead of comparing names, so that adding a
// release does not change the meaning of a condition.
type cephRelease struct {
	Name   string         `json:"name"`
	Number osdmap.Release `json:"number"`
	// Image is the official Ceph image, pinned by digest.
	Image string `json:"image"`
	// PrimaryUpmaps enables the pg-upmap-primary MON command.
	PrimaryUpmaps bool `json:"primary_upmaps"`
	// ClientSessions tells whether the pinned ceph-msgr-go admits clients.
	ClientSessions bool `json:"client_sessions"`
	// MSR enables multi-step retry rules and their pools.
	MSR bool `json:"msr"`
	// ECOptimizations tells whether pools accept allow_ec_optimizations.
	ECOptimizations bool `json:"ec_optimizations"`
	// MGRSessions tells whether ceph-msgr-go opens MGR sessions.
	MGRSessions bool `json:"mgr_sessions"`
}

var (
	// officialImage matches a release tag of the official repository.
	officialImage = regexp.MustCompile(`^quay\.io/ceph/ceph:v((\d+)\.\d+\.\d+)(@sha256:[0-9a-f]{64})?$`)
	// versionOutput matches the output of ceph version.
	versionOutput = regexp.MustCompile(`^ceph version ((\d+)\.\d+\.\d+)`)
)

func readReleases(t *testing.T) map[string]cephRelease {
	t.Helper()
	var list []cephRelease
	if err := json.Unmarshal(releasesJSON, &list); err != nil {
		t.Fatalf("releases.json: %v", err)
	}
	out := map[string]cephRelease{}
	for _, r := range list {
		out[r.Name] = r
	}
	return out
}

// nativeImage returns the image of a live comparison. CEPH_TEST_IMAGE selects
// it, as in the tests of ceph-testcontainers-go. Any image works while
// developing. Only an official one gives compatibility evidence.
func nativeImage(t *testing.T) string {
	t.Helper()
	image := os.Getenv("CEPH_TEST_IMAGE")
	if image == "" {
		image = readReleases(t)[defaultRelease].Image
	}
	if !officialImage.MatchString(image) {
		t.Logf("%s is not an official release image: this run is no compatibility evidence", image)
	}
	return image
}

// runningRelease identifies the release from the output of ceph version. An
// official image must run the version its tag names.
func runningRelease(releases map[string]cephRelease, image, output string) (cephRelease, error) {
	v := versionOutput.FindStringSubmatch(output)
	if v == nil {
		return cephRelease{}, fmt.Errorf("image %s: unexpected version %q", image, output)
	}
	if tag := officialImage.FindStringSubmatch(image); tag != nil && tag[1] != v[1] {
		return cephRelease{}, fmt.Errorf("image %s runs version %s", image, v[1])
	}
	for _, r := range releases {
		if strconv.Itoa(int(r.Number)) == v[2] {
			return r, nil
		}
	}
	return cephRelease{}, fmt.Errorf("image %s: version %s belongs to no release in releases.json", image, v[1])
}

func TestReleases(t *testing.T) {
	releases := readReleases(t)
	if _, ok := releases[defaultRelease]; !ok {
		t.Errorf("default release %s is missing", defaultRelease)
	}
	for name, r := range releases {
		m := officialImage.FindStringSubmatch(r.Image)
		if m == nil || m[3] == "" {
			t.Errorf("%s: %q is not an official image pinned by digest", name, r.Image)
			continue
		}
		if got, err := runningRelease(releases, r.Image, "ceph version "+m[1]+" (0) "+name); err != nil || got.Name != name {
			t.Errorf("%s: identified as %q, %v", name, got.Name, err)
		}
	}
	for _, tc := range []struct{ image, output, want string }{
		{"quay.io/ceph/ceph:v18.2.7", "ceph version 18.2.7 (0) reef", "reef"},
		{"quay.io/ceph/ceph:v20.2.6", "ceph version 20.2.6 (0) tentacle", "tentacle"},
		{"registry.example.com/ceph:dev", "ceph version 19.2.8-5 (0) squid", "squid"},
		{"quay.io/ceph/ceph:v20.2.6", "ceph version 20.2.4 (0) tentacle", ""},
		{"quay.io/ceph/ceph:v1.2.3", "ceph version 1.2.3 (0) none", ""},
		{"registry.example.com/ceph:dev", "", ""},
	} {
		got, err := runningRelease(releases, tc.image, tc.output)
		if got.Name != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%s running %q: got %q, %v, want %q", tc.image, tc.output, got.Name, err, tc.want)
		}
	}
}
