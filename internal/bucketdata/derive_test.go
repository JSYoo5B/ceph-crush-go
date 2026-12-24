package bucketdata_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
	"github.com/JSYoo5B/ceph-crush-go/internal/bucketdata"
)

func TestListSums(t *testing.T) {
	got, err := bucketdata.ListSums([]uint32{1, 2, 3})
	if err != nil || !slices.Equal(got, []uint32{1, 3, 6}) {
		t.Fatalf("got %v %v", got, err)
	}
	if _, err := bucketdata.ListSums([]uint32{1 << 31, 1 << 31}); !errors.Is(err, crush.ErrInvalidInput) {
		t.Fatalf("overflow: %v", err)
	}
}

func TestTreeNodeWeights(t *testing.T) {
	for _, tc := range []struct {
		in, want []uint32
	}{
		{nil, nil},
		{[]uint32{5}, []uint32{0, 5}},
		{[]uint32{1, 2}, []uint32{0, 1, 3, 2}},
		{[]uint32{1, 2, 4}, []uint32{0, 1, 3, 2, 7, 4, 4, 0}},
	} {
		got, err := bucketdata.TreeNodeWeights(tc.in)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%v: got %v %v, want %v", tc.in, got, err, tc.want)
		}
	}
	if _, err := bucketdata.TreeNodeWeights(make([]uint32, 65)); !errors.Is(err, crush.ErrUnsupported) {
		t.Errorf("65 items: %v", err)
	}
	if _, err := bucketdata.TreeNodeWeights([]uint32{1 << 31, 1 << 31}); !errors.Is(err, crush.ErrInvalidInput) {
		t.Errorf("overflow: %v", err)
	}
}

func TestStrawValuesRefusals(t *testing.T) {
	if _, err := bucketdata.StrawValues([]uint32{1}, 2); !errors.Is(err, crush.ErrUnsupported) {
		t.Fatalf("version 2: %v", err)
	}
	got, err := bucketdata.StrawValues([]uint32{0, 0x10000}, 1)
	if err != nil || got[0] != 0 || got[1] != 0x10000 {
		t.Fatalf("got %v %v", got, err)
	}
}
