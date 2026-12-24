package osdmap

import (
	"errors"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
)

// FuzzDecodeCRUSH checks that arbitrary bytes either give a map or an error
// of a documented kind, without panicking.
func FuzzDecodeCRUSH(f *testing.F) {
	sample, ends := sampleCRUSH()
	f.Add(sample)
	f.Add(sample[:ends.names])
	f.Add(sample[:ends.classes])
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := DecodeCRUSH(data)
		if (m == nil) == (err == nil) {
			t.Fatalf("map %v with error %v", m, err)
		}
		if err != nil && !errors.Is(err, ErrCorrupt) && !errors.Is(err, crush.ErrUnsupported) && !errors.Is(err, crush.ErrInvalidInput) {
			t.Fatalf("undocumented error %v", err)
		}
	})
}
