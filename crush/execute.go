package crush

import "fmt"

// execution holds the state of one rule execution. Every call of
// Map.Execute owns its execution, so concurrent calls share nothing
// mutable.
type execution struct {
	m       *Map
	rule    RuleID
	x       uint32
	weights []uint32
	args    []*chooseArg // per bucket index; nil without choose_args
	perm    []uint32     // scratch for permutationPick
	work    int          // units left of maxWork
}

// spend accounts for work before it is done.
func (e *execution) spend(units int) error {
	e.work -= units
	if e.work < 0 {
		return e.exhausted()
	}
	return nil
}

func (e *execution) exhausted() error {
	return unsupported(fmt.Sprintf("rule %d", e.rule), fmt.Sprintf("selection needs more than %d units of work", maxWork))
}

func (e *execution) argFor(b *bucket) *chooseArg {
	if e.args == nil {
		return nil
	}
	return e.args[b.index]
}

func (e *execution) scratchPerm(n int) []uint32 {
	if cap(e.perm) < n {
		e.perm = make([]uint32, n)
	}
	return e.perm[:n]
}

func (e *execution) bucket(id ItemID) *bucket { return e.m.buckets[-1-int64(id)] }

// itemType returns the type of an item: 0 for a device, the bucket type for
// a bucket.
func (e *execution) itemType(item ItemID) int32 {
	if item >= 0 {
		return 0
	}
	return int32(e.bucket(item).typ)
}

// Execute runs rule for CRUSH input x and returns at most numRep items.
// The caller owns the returned slice. A successful result may be short.
// Indep selections preserve holes as None. MSRIndep always returns
// numRep positions.
//
// weights contains 16.16 device weights indexed by device ID. During
// selection, devices outside the slice or at zero weight are out. A weight of
// 0x10000 or more keeps a device. Intermediate values let a fraction of
// inputs select it. An explicit take followed by emit bypasses selection.
// Execute reads weights only during this call.
//
// argsIndex selects a ChooseArgSet. If that set is missing, Execute
// tries index -1, then the bucket's own weights and IDs.
//
// A missing rule or negative numRep returns an error wrapping ErrInvalidInput.
// ErrUnsupported covers a rule with an unsupported type, step, MSR layout or
// setting, which the *InputError locates, for example "rule 3.steps[1].op".
// It also covers numRep above MaxResultSize, an MSR block whose
// effective counts multiply to more than 1<<20, an undefined selection such as
// reaching a tree leaf without an item, or a selection that needs too much
// work. The work limit ends every call within about a second, whatever the map
// contains. Only flat buckets of a thousand or more devices with none
// available come close to it otherwise. On error the result is nil.
func (m *Map) Execute(rule RuleID, x uint32, numRep int, weights []uint32, argsIndex int64) ([]ItemID, error) {
	r, ok := m.rules[rule]
	if !ok {
		return nil, invalid("rule", fmt.Sprintf("rule %d does not exist", rule))
	}
	if r.refusal != nil {
		return nil, r.refusal
	}
	if numRep < 0 {
		return nil, invalid("num_rep", fmt.Sprintf("%d is negative", numRep))
	}
	if numRep > MaxResultSize {
		return nil, unsupported("num_rep", fmt.Sprintf("%d exceeds %d", numRep, MaxResultSize))
	}
	e := &execution{m: m, rule: rule, x: x, weights: weights, work: maxWork}
	if args, ok := m.chooseArgs[argsIndex]; ok {
		e.args = args
	} else if args, ok := m.chooseArgs[-1]; ok {
		e.args = args
	}
	if r.typ == MSRFirstN || r.typ == MSRIndep {
		return e.runMSR(r, numRep)
	}
	return e.runClassic(r, numRep)
}

// classicSettings are the retry settings of a replicated or erasure rule.
// They start from the tunables and set steps change them for the steps that
// follow.
type classicSettings struct {
	tries         uint32 // attempts per result of a choose step
	leafTries     uint32 // attempts of the leaf descent; 0 means default
	localRetries  uint32
	localFallback uint32
	varyR         uint32
	stable        bool
}

// runClassic executes a replicated or erasure rule. The working vector holds
// the items the previous step produced; a choose step replaces it with the
// items chosen under each of them, and emit appends it to the result.
func (e *execution) runClassic(r *rule, numRep int) ([]ItemID, error) {
	t := e.m.tunables
	// The tunable counts retries; a choose step makes one more attempt.
	s := classicSettings{
		tries:         t.ChooseTotalTries + 1,
		localRetries:  t.ChooseLocalTries,
		localFallback: t.ChooseLocalFallbackTries,
		varyR:         uint32(t.ChooseLeafVaryR),
		stable:        t.ChooseLeafStable != 0,
	}
	result := make([]ItemID, 0, numRep)
	work := make([]ItemID, 0, numRep)
	next := make([]ItemID, numRep)
	leaves := make([]ItemID, numRep)
	for _, step := range r.steps {
		a := step.Arg1
		switch step.Op {
		case OpTake:
			work = append(work[:0], ItemID(a))
		case OpSetChooseTries:
			if a > 0 {
				s.tries = uint32(a)
			}
		case OpSetChooseLeafTries:
			if a > 0 {
				s.leafTries = uint32(a)
			}
		case OpSetChooseLocalTries:
			if a >= 0 {
				s.localRetries = uint32(a)
			}
		case OpSetChooseLocalFallbackTries:
			if a >= 0 {
				s.localFallback = uint32(a)
			}
		case OpSetChooseLeafVaryR:
			if a >= 0 {
				s.varyR = uint32(a)
			}
		case OpSetChooseLeafStable:
			if a >= 0 {
				s.stable = a != 0
			}
		case OpChooseFirstN, OpChooseIndep, OpChooseLeafFirstN, OpChooseLeafIndep:
			if len(work) == 0 {
				continue
			}
			if err := e.spend(len(work)); err != nil {
				return nil, err
			}
			produced, err := e.chooseStep(step, s, work, next, leaves, numRep)
			if err != nil {
				return nil, err
			}
			work, next = next[:produced], work[:cap(work)]
		case OpEmit:
			for _, item := range work {
				if len(result) == numRep {
					break
				}
				result = append(result, item)
			}
			work = work[:0]
		}
	}
	return result, nil
}

// chooseStep runs one choose or chooseleaf step for every item of work that
// is a bucket and writes the chosen items to out. It returns the number of
// items written.
func (e *execution) chooseStep(step Step, s classicSettings, work, out, leaves []ItemID, numRep int) (int, error) {
	firstN := step.Op == OpChooseFirstN || step.Op == OpChooseLeafFirstN
	leaf := step.Op == OpChooseLeafFirstN || step.Op == OpChooseLeafIndep
	target := step.Arg2
	produced := 0
	for _, from := range work {
		count := int(step.Arg1)
		if count <= 0 {
			count += numRep
			if count <= 0 {
				continue
			}
		}
		if from >= 0 {
			// A device or None: the pinned release skips it.
			continue
		}
		root := e.bucket(from)
		room := numRep - produced
		var err error
		if firstN {
			p := firstNParams{
				count:         count,
				target:        target,
				tries:         s.tries,
				localRetries:  s.localRetries,
				localFallback: s.localFallback,
				leaf:          leaf,
				varyR:         s.varyR,
				stable:        s.stable,
			}
			switch {
			case s.leafTries > 0:
				p.leafTries = s.leafTries
			case e.m.tunables.ChooseLeafDescendOnce != 0:
				p.leafTries = 1
			default:
				p.leafTries = s.tries
			}
			var n int
			n, err = e.firstN(root, p, out[produced:], leaves[produced:], 0, room, 0)
			produced += n
		} else {
			width := min(count, room)
			leafTries := s.leafTries
			if leafTries == 0 {
				leafTries = 1
			}
			p := indepParams{count: count, target: target, tries: s.tries, leafTries: leafTries, leaf: leaf}
			var leafOut []ItemID
			if leaf {
				leafOut = leaves[produced : produced+width]
			}
			err = e.indep(root, p, out[produced:produced+width], leafOut, 0)
			produced += width
		}
		if err != nil {
			return 0, err
		}
	}
	if leaf {
		copy(out[:produced], leaves[:produced])
	}
	return produced, nil
}
