package integration

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/integration/convert"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// placementInput combines the dumps and binary maps from a single export.
func placementInput(sections map[string][]byte, markedOut bool) (placement.Spec, error) {
	bin, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sections["bin"])))
	if err != nil {
		return placement.Spec{}, fmt.Errorf("CRUSH map: %w", err)
	}
	cm, _, err := convert.CRUSHStored(sections["crush"], bin)
	if err != nil {
		return placement.Spec{}, fmt.Errorf("CRUSH dump: %w", err)
	}
	m, err := crush.NewMap(cm.Spec)
	if err != nil {
		return placement.Spec{}, err
	}

	// osdmaptool --mark-out changes only the in-memory dump. This case
	// runs before OSD removal, so the dump still has all device weights.
	if markedOut {
		return convert.OSDMap(sections["osd"], m)
	}
	osdBin, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sections["osdbin"])))
	if err != nil {
		return placement.Spec{}, fmt.Errorf("OSDMap: %w", err)
	}
	return convert.OSDMapStored(sections["osd"], osdBin, m)
}

func TestPlacementInputRequiresStoredMap(t *testing.T) {
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("testdata", "v1", "cases", "algorithms", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	sections := map[string][]byte{
		"crush":  read("dump.json"),
		"bin":    []byte(base64.StdEncoding.EncodeToString(read("map.bin"))),
		"osd":    []byte(`{"epoch":42,"max_osd":0}`),
		"osdbin": []byte("CA=="), // Only the first byte of the OSDMap header.
	}
	if _, err := placementInput(sections, false); err == nil || !strings.Contains(err.Error(), "osdmap:") {
		t.Fatalf("truncated OSDMap: expected a binary map error, got %v", err)
	}
	if spec, err := placementInput(sections, true); err != nil || spec.Epoch != 42 {
		t.Fatalf("offline mark-out: got epoch %d, error %v", spec.Epoch, err)
	}
}
