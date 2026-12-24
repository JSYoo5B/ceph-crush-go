package placement

import (
	"errors"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
)

// Ceph stores a shard in a signed byte. A larger erasure pool would give its
// high positions negative shards.
func TestErasurePoolSizeLimit(t *testing.T) {
	for _, c := range []struct {
		typ  PoolType
		size uint8
		want error
	}{
		{Erasure, 128, nil},
		{Erasure, 129, crush.ErrUnsupported},
		{Replicated, 255, nil},
	} {
		s := testSpec(t)
		s.PGTemp = nil
		for i := range s.Pools {
			if s.Pools[i].Type == c.typ {
				s.Pools[i].Size = c.size
			}
		}
		if _, err := NewCluster(s); !errors.Is(err, c.want) {
			t.Errorf("type %d size %d: got %v, want %v", c.typ, c.size, err, c.want)
		}
	}
}
