package crush_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/JSYoo5B/ceph-crush-go/crush"
)

var jewel = crush.Tunables{
	ChooseTotalTries:      50,
	ChooseLeafDescendOnce: 1,
	ChooseLeafVaryR:       1,
	ChooseLeafStable:      1,
	StrawCalcVersion:      1,
	AllowedBucketAlgs:     54,
	MSRDescents:           100,
	MSRCollisionTries:     100,
}

// smallSpec returns two straw2 hosts of two devices under a straw2 root,
// with a replicated chooseleaf rule (ID 0) and an MSR indep rule (ID 1).
func smallSpec() crush.Spec {
	return crush.Spec{
		MaxDevices: 4,
		Buckets: []crush.Bucket{
			{ID: -1, Type: 3, Algorithm: crush.Straw2, Items: []crush.ItemID{-2, -3}, Weights: []uint32{0x20000, 0x20000}},
			{ID: -2, Type: 1, Algorithm: crush.Straw2, Items: []crush.ItemID{0, 1}, Weights: []uint32{0x10000, 0x10000}},
			{ID: -3, Type: 1, Algorithm: crush.Straw2, Items: []crush.ItemID{2, 3}, Weights: []uint32{0x10000, 0x10000}},
		},
		Rules: []crush.Rule{
			{ID: 0, Type: crush.Replicated, Steps: []crush.Step{
				{Op: crush.OpTake, Arg1: -1}, {Op: crush.OpChooseLeafFirstN, Arg1: 0, Arg2: 1}, {Op: crush.OpEmit},
			}},
			{ID: 1, Type: crush.MSRIndep, Steps: []crush.Step{
				{Op: crush.OpTake, Arg1: -1}, {Op: crush.OpChooseMSR, Arg1: 2, Arg2: 1}, {Op: crush.OpChooseMSR, Arg1: 1, Arg2: 0}, {Op: crush.OpEmit},
			}},
		},
		Tunables: jewel,
	}
}

func TestNewMapRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		edit   func(*crush.Spec)
		target error
	}{
		{"negative max devices", func(s *crush.Spec) { s.MaxDevices = -1 }, crush.ErrInvalidInput},
		{"device beyond max", func(s *crush.Spec) { s.MaxDevices = 3 }, crush.ErrInvalidInput},
		{"duplicate bucket", func(s *crush.Spec) { s.Buckets = append(s.Buckets, s.Buckets[1]) }, crush.ErrInvalidInput},
		{"missing bucket", func(s *crush.Spec) { s.Buckets[0].Items[1] = -9 }, crush.ErrInvalidInput},
		{"positive bucket id", func(s *crush.Spec) { s.Buckets[1].ID = 5 }, crush.ErrInvalidInput},
		{"cycle", func(s *crush.Spec) { s.Buckets[1].Items[0] = -1 }, crush.ErrInvalidInput},
		{"bucket type 0", func(s *crush.Spec) { s.Buckets[1].Type = 0 }, crush.ErrInvalidInput},
		{"weights length", func(s *crush.Spec) { s.Buckets[1].Weights = s.Buckets[1].Weights[:1] }, crush.ErrInvalidInput},
		{"unknown algorithm", func(s *crush.Spec) { s.Buckets[1].Algorithm = 6 }, crush.ErrUnsupported},
		{"unknown hash", func(s *crush.Spec) { s.Buckets[1].Hash = 1 }, crush.ErrUnsupported},
		{"unused algorithm data", func(s *crush.Spec) { s.Buckets[1].ListSums = []uint32{1, 2} }, crush.ErrInvalidInput},
		{"list without sums", func(s *crush.Spec) { s.Buckets[1].Algorithm = crush.List }, crush.ErrInvalidInput},
		{"straw without straws", func(s *crush.Spec) { s.Buckets[1].Algorithm = crush.Straw }, crush.ErrInvalidInput},
		{"tree node count", func(s *crush.Spec) {
			s.Buckets[1].Algorithm = crush.Tree
			s.Buckets[1].TreeNodeWeights = []uint32{0, 1, 2}
		}, crush.ErrInvalidInput},
		{"uniform mixed weights", func(s *crush.Spec) {
			s.Buckets[1].Algorithm = crush.Uniform
			s.Buckets[1].Weights[1] = 7
		}, crush.ErrInvalidInput},
		{"duplicate rule", func(s *crush.Spec) { s.Rules[1].ID = 0 }, crush.ErrInvalidInput},
		{"vary_r too large", func(s *crush.Spec) { s.Tunables.ChooseLeafVaryR = 33 }, crush.ErrUnsupported},
		{"tries too large", func(s *crush.Spec) { s.Tunables.ChooseTotalTries = crush.MaxTries + 1 }, crush.ErrUnsupported},
		{"choose_args missing bucket", func(s *crush.Spec) {
			s.ChooseArgs = []crush.ChooseArgSet{{Index: 0, Buckets: []crush.ChooseArg{{Bucket: -8}}}}
		}, crush.ErrInvalidInput},
		{"choose_args ids length", func(s *crush.Spec) {
			s.ChooseArgs = []crush.ChooseArgSet{{Index: 0, Buckets: []crush.ChooseArg{{Bucket: -1, IDs: []crush.ItemID{1}}}}}
		}, crush.ErrInvalidInput},
		{"choose_args weight set length", func(s *crush.Spec) {
			s.ChooseArgs = []crush.ChooseArgSet{{Index: 0, Buckets: []crush.ChooseArg{{Bucket: -1, WeightSets: [][]uint32{{1, 2, 3}}}}}}
		}, crush.ErrInvalidInput},
		{"duplicate choose_args index", func(s *crush.Spec) {
			s.ChooseArgs = []crush.ChooseArgSet{{Index: 0}, {Index: 0}}
		}, crush.ErrInvalidInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := smallSpec()
			tc.edit(&s)
			_, err := crush.NewMap(s)
			if !errors.Is(err, tc.target) {
				t.Fatalf("err = %v, want %v", err, tc.target)
			}
			var ie *crush.InputError
			if !errors.As(err, &ie) || ie.Field == "" || ie.Reason == "" {
				t.Fatalf("err = %#v, want *InputError with field and reason", err)
			}
		})
	}
}

// TestNewMapErrorFields pins the location reported for refusals in nested
// data, which NewMap assembles from the failing check and its callers.
func TestNewMapErrorFields(t *testing.T) {
	args := func(a ...crush.ChooseArg) []crush.ChooseArgSet {
		return []crush.ChooseArgSet{{Index: 7}, {Index: 0, Buckets: a}}
	}
	for want, edit := range map[string]func(*crush.Spec){
		"buckets[1].id":        func(s *crush.Spec) { s.Buckets[1].ID = 5 },
		"buckets[3].id":        func(s *crush.Spec) { s.Buckets = append(s.Buckets, s.Buckets[1]) },
		"buckets[1].type":      func(s *crush.Spec) { s.Buckets[1].Type = 0 },
		"buckets[2].weights":   func(s *crush.Spec) { s.Buckets[2].Weights = nil },
		"buckets[2].list_sums": func(s *crush.Spec) { s.Buckets[2].ListSums = []uint32{1} },
		"bucket -1.items[1]":   func(s *crush.Spec) { s.Buckets[0].Items[1] = -9 },
		"choose_args[1].buckets[1].ids": func(s *crush.Spec) {
			s.ChooseArgs = args(crush.ChooseArg{Bucket: -1}, crush.ChooseArg{Bucket: -2, IDs: []crush.ItemID{1}})
		},
		"choose_args[1].buckets[1].bucket": func(s *crush.Spec) {
			s.ChooseArgs = args(crush.ChooseArg{Bucket: -1}, crush.ChooseArg{Bucket: -1})
		},
		"choose_args[1].buckets[0].weight_sets[1]": func(s *crush.Spec) {
			s.ChooseArgs = args(crush.ChooseArg{Bucket: -1, WeightSets: [][]uint32{{1, 2}, {1}}})
		},
		"buckets[1].weights[1]": func(s *crush.Spec) {
			s.Buckets[1].Algorithm = crush.Uniform
			s.Buckets[1].Weights[1] = 7
		},
	} {
		s := smallSpec()
		edit(&s)
		_, err := crush.NewMap(s)
		var ie *crush.InputError
		if !errors.As(err, &ie) || ie.Field != want {
			t.Errorf("err = %v, want field %q", err, want)
		}
	}
}

// TestRefusedRule checks that a rule without a supported result fails when it
// is executed and leaves the other rule of the map usable.
func TestRefusedRule(t *testing.T) {
	weights := []uint32{0x10000, 0x10000, 0x10000, 0x10000}
	for _, tc := range []struct {
		name string
		edit func(*crush.Spec)
	}{
		{"unknown rule type", func(s *crush.Spec) { s.Rules[0].Type = 2 }},
		{"unknown op", func(s *crush.Spec) { s.Rules[0].Steps[1].Op = 5 }},
		{"msr step in classic rule", func(s *crush.Spec) { s.Rules[0].Steps[1].Op = crush.OpChooseMSR }},
		{"classic step in msr rule", func(s *crush.Spec) { s.Rules[1].Steps[1].Op = crush.OpChooseFirstN }},
		{"msr take of a device", func(s *crush.Spec) { s.Rules[1].Steps = []crush.Step{{Op: crush.OpTake, Arg1: 1}, {Op: crush.OpEmit}} }},
		{"msr without choose", func(s *crush.Spec) { s.Rules[1].Steps = []crush.Step{{Op: crush.OpTake, Arg1: -1}, {Op: crush.OpEmit}} }},
		{"msr last step not leaf", func(s *crush.Spec) { s.Rules[1].Steps[2].Arg2 = 1 }},
		{"msr inner step leaf", func(s *crush.Spec) { s.Rules[1].Steps[1].Arg2 = 0 }},
		{"msr missing emit", func(s *crush.Spec) { s.Rules[1].Steps = s.Rules[1].Steps[:3] }},
		{"msr negative count", func(s *crush.Spec) { s.Rules[1].Steps[1].Arg1 = -1 }},
		{"vary_r step too large", func(s *crush.Spec) {
			s.Rules[0].Steps = append([]crush.Step{{Op: crush.OpSetChooseLeafVaryR, Arg1: 40}}, s.Rules[0].Steps...)
		}},
		{"tries step too large", func(s *crush.Spec) {
			s.Rules[0].Steps[0] = crush.Step{Op: crush.OpSetChooseTries, Arg1: crush.MaxTries + 1}
		}},
		{"msr take missing bucket", func(s *crush.Spec) { s.Rules[1].Steps[0].Arg1 = -7 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			intact := smallSpec()
			s := smallSpec()
			tc.edit(&s)
			m, err := crush.NewMap(s)
			if err != nil {
				t.Fatal(err)
			}
			want, err := crush.NewMap(intact)
			if err != nil {
				t.Fatal(err)
			}
			refused := 0
			for i, r := range s.Rules {
				got, err := m.Execute(r.ID, 1, 2, weights, 0)
				if reflect.DeepEqual(r, intact.Rules[i]) {
					ref, _ := want.Execute(r.ID, 1, 2, weights, 0)
					if err != nil || !slices.Equal(got, ref) {
						t.Errorf("intact rule %d: got %v, %v, want %v", r.ID, got, err, ref)
					}
					continue
				}
				refused++
				var ie *crush.InputError
				if got != nil || !errors.Is(err, crush.ErrUnsupported) || !errors.As(err, &ie) ||
					!strings.HasPrefix(ie.Field, fmt.Sprintf("rule %d.", r.ID)) || ie.Reason == "" {
					t.Errorf("rule %d: got %v, %v, want ErrUnsupported naming the rule", r.ID, got, err)
				}
				if typ, ok := m.RuleType(r.ID); !ok || typ != r.Type {
					t.Errorf("RuleType(%d) = %d, %v", r.ID, typ, ok)
				}
			}
			if refused != 1 {
				t.Errorf("%d rules refused, want 1", refused)
			}
		})
	}
}

func TestExecuteRefusals(t *testing.T) {
	m, err := crush.NewMap(smallSpec())
	if err != nil {
		t.Fatal(err)
	}
	w := []uint32{0x10000, 0x10000, 0x10000, 0x10000}
	if _, err := m.Execute(9, 1, 2, w, 0); !errors.Is(err, crush.ErrInvalidInput) {
		t.Errorf("missing rule: %v", err)
	}
	if _, err := m.Execute(0, 1, -1, w, 0); !errors.Is(err, crush.ErrInvalidInput) {
		t.Errorf("negative num_rep: %v", err)
	}
	if _, err := m.Execute(0, 1, crush.MaxResultSize+1, w, 0); !errors.Is(err, crush.ErrUnsupported) {
		t.Errorf("large num_rep: %v", err)
	}
	if got, err := m.Execute(0, 1, 0, w, 0); err != nil || len(got) != 0 {
		t.Errorf("num_rep 0: %v %v", got, err)
	}
}

// TestTreeLeafWithoutItem checks that a tree whose node weights lead to a
// leaf beyond the items is refused at execution, where the pinned release
// reads past its item array.
func TestTreeLeafWithoutItem(t *testing.T) {
	s := crush.Spec{
		MaxDevices: 3,
		Buckets: []crush.Bucket{{
			ID: -1, Type: 1, Algorithm: crush.Tree,
			Items: []crush.ItemID{0, 1, 2}, Weights: []uint32{0, 0, 0},
			TreeNodeWeights: make([]uint32, 8),
		}},
		Rules:    []crush.Rule{{ID: 0, Type: crush.Replicated, Steps: []crush.Step{{Op: crush.OpTake, Arg1: -1}, {Op: crush.OpChooseFirstN, Arg1: 1, Arg2: 0}, {Op: crush.OpEmit}}}},
		Tunables: jewel,
	}
	m, err := crush.NewMap(s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Execute(0, 5, 1, []uint32{0x10000, 0x10000, 0x10000}, 0); !errors.Is(err, crush.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}

// TestNoAliasing checks that NewMap copies its input and that results are
// fresh copies.
func TestNoAliasing(t *testing.T) {
	s := smallSpec()
	m, err := crush.NewMap(s)
	if err != nil {
		t.Fatal(err)
	}
	w := []uint32{0x10000, 0x10000, 0x10000, 0x10000}
	before, err := m.Execute(0, 42, 2, w, 0)
	if err != nil {
		t.Fatal(err)
	}
	s.Buckets[0].Items[0], s.Buckets[0].Items[1] = -3, -2
	s.Rules[0].Steps[1].Arg2 = 0
	before[0] = 99
	again, err := m.Execute(0, 42, 2, w, 0)
	if err != nil {
		t.Fatal(err)
	}
	before[0] = again[0]
	if !slices.Equal(before, again) {
		t.Fatalf("result changed after editing the input: %v vs %v", before, again)
	}
}

// TestConcurrentExecute runs one map from many goroutines; run with -race.
func TestConcurrentExecute(t *testing.T) {
	m, err := crush.NewMap(smallSpec())
	if err != nil {
		t.Fatal(err)
	}
	w := []uint32{0x10000, 0x8000, 0x10000, 0}
	want := make([][]crush.ItemID, 64)
	for x := range want {
		want[x], _ = m.Execute(crush.RuleID(x%2), uint32(x), 2, w, 0)
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for x := range want {
				got, err := m.Execute(crush.RuleID(x%2), uint32(x), 2, w, 0)
				if err != nil || !slices.Equal(got, want[x]) {
					t.Errorf("x %d: %v %v, want %v", x, got, err, want[x])
				}
			}
		}()
	}
	wg.Wait()
}

func TestListSums(t *testing.T) {
	got, err := crush.ListSums([]uint32{1, 2, 3})
	if err != nil || !slices.Equal(got, []uint32{1, 3, 6}) {
		t.Fatalf("got %v %v", got, err)
	}
	if _, err := crush.ListSums([]uint32{1 << 31, 1 << 31}); !errors.Is(err, crush.ErrInvalidInput) {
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
		got, err := crush.TreeNodeWeights(tc.in)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%v: got %v %v, want %v", tc.in, got, err, tc.want)
		}
	}
	if _, err := crush.TreeNodeWeights(make([]uint32, 65)); !errors.Is(err, crush.ErrUnsupported) {
		t.Errorf("65 items: %v", err)
	}
	if _, err := crush.TreeNodeWeights([]uint32{1 << 31, 1 << 31}); !errors.Is(err, crush.ErrInvalidInput) {
		t.Errorf("overflow: %v", err)
	}
}

func TestStrawValuesRefusals(t *testing.T) {
	if _, err := crush.StrawValues([]uint32{1}, 2); !errors.Is(err, crush.ErrUnsupported) {
		t.Fatalf("version 2: %v", err)
	}
	got, err := crush.StrawValues([]uint32{0, 0x10000}, 1)
	if err != nil || got[0] != 0 || got[1] != 0x10000 {
		t.Fatalf("got %v %v", got, err)
	}
}

// TestExecuteWorkLimit checks that settings which NewMap accepts one by one
// cannot multiply into a call that runs for minutes. Every device is out, so
// that no attempt succeeds.
func TestExecuteWorkLimit(t *testing.T) {
	classic := func(steps ...crush.Step) func(*crush.Spec) {
		return func(s *crush.Spec) {
			steps = append([]crush.Step{{Op: crush.OpTake, Arg1: -1}}, append(steps, crush.Step{Op: crush.OpEmit})...)
			s.Rules = []crush.Rule{{ID: 0, Type: crush.Replicated, Steps: steps}}
		}
	}
	msr := func(edit func(*crush.Tunables)) func(*crush.Spec) {
		return func(s *crush.Spec) {
			s.Rules = []crush.Rule{{ID: 0, Type: crush.MSRIndep, Steps: []crush.Step{
				{Op: crush.OpTake, Arg1: -1}, {Op: crush.OpChooseMSR, Arg1: 0, Arg2: 1},
				{Op: crush.OpChooseMSR, Arg1: 1}, {Op: crush.OpEmit}}}}
			edit(&s.Tunables)
		}
	}
	for name, edit := range map[string]func(*crush.Spec){
		"firstn count": classic(crush.Step{Op: crush.OpChooseLeafFirstN, Arg1: 1 << 30, Arg2: 1}),
		"firstn count of an empty bucket": func(s *crush.Spec) {
			classic(crush.Step{Op: crush.OpChooseFirstN, Arg1: 1 << 30})(s)
			s.Buckets = append(s.Buckets, crush.Bucket{ID: -9, Type: 1, Algorithm: crush.Straw2})
			s.Rules[0].Steps[0].Arg1 = -9
		},
		"local fallback tries": func(s *crush.Spec) {
			classic(crush.Step{Op: crush.OpChooseLeafFirstN, Arg2: 1})(s)
			s.Tunables.ChooseLocalFallbackTries = crush.MaxTries
		},
		"indep tries and leaf tries": classic(
			crush.Step{Op: crush.OpSetChooseTries, Arg1: crush.MaxTries},
			crush.Step{Op: crush.OpSetChooseLeafTries, Arg1: crush.MaxTries},
			crush.Step{Op: crush.OpChooseLeafIndep, Arg2: 1}),
		"msr descents": msr(func(t *crush.Tunables) { t.MSRDescents, t.MSRCollisionTries = crush.MaxTries, crush.MaxTries }),
		"msr steps": func(s *crush.Spec) {
			steps := []crush.Step{{Op: crush.OpTake, Arg1: -1}}
			for range 1 << 15 {
				steps = append(steps, crush.Step{Op: crush.OpChooseMSR, Arg1: 1, Arg2: 1})
			}
			steps = append(steps, crush.Step{Op: crush.OpChooseMSR, Arg1: 1}, crush.Step{Op: crush.OpEmit})
			s.Rules = []crush.Rule{{ID: 0, Type: crush.MSRFirstN, Steps: steps}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := smallSpec()
			edit(&s)
			m, err := crush.NewMap(s)
			if err != nil {
				t.Fatal(err)
			}
			got, err := m.Execute(0, 1, crush.MaxResultSize, make([]uint32, s.MaxDevices), 0)
			if got != nil || !errors.Is(err, crush.ErrUnsupported) {
				t.Errorf("got %d items, %v, want ErrUnsupported", len(got), err)
			}
		})
	}
}

// TestExecuteAllDevicesOut checks that a large flat bucket without an
// available device, the most expensive real input, stays within the limit.
func TestExecuteAllDevicesOut(t *testing.T) {
	const devices = 1000
	root := crush.Bucket{ID: -1, Type: 1, Algorithm: crush.Straw2}
	for i := range crush.ItemID(devices) {
		root.Items = append(root.Items, i)
		root.Weights = append(root.Weights, 0x10000)
	}
	m, err := crush.NewMap(crush.Spec{
		MaxDevices: devices, Buckets: []crush.Bucket{root}, Tunables: jewel,
		Rules: []crush.Rule{{ID: 0, Type: crush.Erasure, Steps: []crush.Step{
			{Op: crush.OpSetChooseLeafTries, Arg1: 5}, {Op: crush.OpSetChooseTries, Arg1: 100},
			{Op: crush.OpTake, Arg1: -1}, {Op: crush.OpChooseIndep}, {Op: crush.OpEmit}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.Execute(0, 1, 20, make([]uint32, devices), 0)
	if err != nil || len(got) != 20 {
		t.Fatalf("got %v, %v, want 20 holes", got, err)
	}
	for _, item := range got {
		if item != crush.None {
			t.Fatalf("got %v, want 20 holes", got)
		}
	}
}
