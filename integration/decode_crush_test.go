package integration

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/osdmap"
)

// TestDecodeCRUSH decodes the binary map of every V1 case. The result must
// equal the map built from the stock dump, including unexported state, and
// reproduce the stock mappings. CEPH_CRUSH_V1_DIR selects other vectors as
// in TestV1Vectors.
func TestDecodeCRUSH(t *testing.T) {
	dir := os.Getenv("CEPH_CRUSH_V1_DIR")
	if dir == "" {
		dir = filepath.Join("testdata", "v1")
	}
	cases, err := filepath.Glob(filepath.Join(dir, "cases", "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatalf("no V1 vectors under %s", dir)
	}
	for _, c := range cases {
		t.Run(filepath.Base(c), func(t *testing.T) {
			v, _ := loadCase(t, c)
			want, err := crush.NewMap(v.Spec)
			if err != nil {
				t.Fatal(err)
			}
			bin, err := os.ReadFile(filepath.Join(c, "map.bin"))
			if err != nil {
				t.Fatal(err)
			}
			got, err := osdmap.DecodeCRUSH(bin)
			if err != nil {
				t.Fatalf("DecodeCRUSH: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Error("decoded map differs from the stock dump")
			}
			checkMappings(t, got, v, filepath.Join(c, "mappings.txt"))
		})
	}
}
