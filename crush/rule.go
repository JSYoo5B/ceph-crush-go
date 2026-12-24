package crush

import (
	"fmt"
	"slices"
)

// addRule adds a rule to the map. Only its ID can make the map invalid.
//
// Stock Ceph keeps every rule and looks at the steps when it runs one, so a
// rule nobody uses must not make the other rules unavailable. A rule this
// library cannot execute with a known stock result keeps its refusal, and
// Execute returns it.
func (m *Map) addRule(field string, r Rule) error {
	if r.ID < 0 {
		return invalid(field+".id", fmt.Sprintf("%d is negative", r.ID))
	}
	if _, dup := m.rules[r.ID]; dup {
		return invalid(field+".id", fmt.Sprintf("duplicate rule ID %d", r.ID))
	}
	nr := &rule{id: r.ID, typ: r.Type, steps: slices.Clone(r.Steps)}
	field = fmt.Sprintf("rule %d", r.ID)
	var err error
	switch r.Type {
	case Replicated, Erasure:
		m.dropMissingTakes(nr.steps)
		err = checkClassicSteps(field, nr.steps)
	case MSRFirstN, MSRIndep:
		err = m.checkMSRSteps(field, nr.steps)
	default:
		// The pinned releases run any other type like a classic rule. A
		// release that defines the type would not.
		err = unsupported(field+".type", fmt.Sprintf("rule type %d is not defined", r.Type))
	}
	nr.refusal = err
	m.rules[r.ID] = nr
	return nil
}

// dropMissingTakes replaces every take of a bucket or device that does not
// exist with a noop. Stock Ceph ignores such a step of a classic rule, so the
// items selected before it stay in effect. A removed bucket leaves such steps
// behind.
func (m *Map) dropMissingTakes(steps []Step) {
	for i, s := range steps {
		if s.Op == OpTake && m.checkItem(ItemID(s.Arg1)) != nil {
			steps[i] = Step{Op: OpNoop}
		}
	}
}

func checkTries(field string, v int32) error {
	if v > MaxTries {
		return unsupported(field, fmt.Sprintf("%d exceeds %d", v, MaxTries))
	}
	return nil
}

// checkClassicSteps validates the steps of a replicated or erasure rule. The
// pinned releases ignore a step they do not define, and an MSR step. Such a
// rule was written for a release that gives the step a meaning, so the result
// of ignoring it would be wrong there.
func checkClassicSteps(field string, steps []Step) error {
	for i, s := range steps {
		sf := fmt.Sprintf("%s.steps[%d]", field, i)
		var err error
		switch s.Op {
		case OpNoop, OpEmit, OpChooseFirstN, OpChooseIndep, OpChooseLeafFirstN, OpChooseLeafIndep, OpSetChooseLeafStable, OpTake:
		case OpSetChooseTries, OpSetChooseLeafTries, OpSetChooseLocalTries, OpSetChooseLocalFallbackTries:
			err = checkTries(sf+".arg1", s.Arg1)
		case OpSetChooseLeafVaryR:
			if s.Arg1 > maxVaryR {
				err = unsupported(sf+".arg1", fmt.Sprintf("vary_r %d exceeds %d", s.Arg1, maxVaryR))
			}
		case OpSetMSRDescents, OpSetMSRCollisionTries, OpChooseMSR:
			err = unsupported(sf+".op", fmt.Sprintf("op %d belongs to MSR rules", s.Op))
		default:
			err = unsupported(sf+".op", fmt.Sprintf("op %d is not defined", s.Op))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// checkMSRSteps validates the shape of an MSR rule: a prefix of MSR
// tunable steps, then blocks of one take step, choosemsr steps and one emit
// step. The take selects a bucket and is followed by at least one choosemsr
// step; every choosemsr step but the last selects a bucket type and the last
// selects devices (type 0). Other shapes have an empty, partial or undefined
// stock result. In particular the pinned release never leaves a block whose
// take selects a device: it emits the device again and again without bound.
func (m *Map) checkMSRSteps(field string, steps []Step) error {
	i := 0
	for ; i < len(steps); i++ {
		s := steps[i]
		if s.Op != OpSetMSRDescents && s.Op != OpSetMSRCollisionTries {
			break
		}
		sf := fmt.Sprintf("%s.steps[%d].arg1", field, i)
		if s.Arg1 < 0 {
			return unsupported(sf, fmt.Sprintf("%d is negative", s.Arg1))
		}
		if err := checkTries(sf, s.Arg1); err != nil {
			return err
		}
	}
	for i < len(steps) {
		sf := fmt.Sprintf("%s.steps[%d]", field, i)
		take := steps[i]
		if take.Op != OpTake {
			return unsupported(sf+".op", fmt.Sprintf("op %d where an MSR block must start with take", take.Op))
		}
		if m.checkItem(ItemID(take.Arg1)) != nil {
			// The pinned releases read a missing bucket here and crash.
			return unsupported(sf+".arg1", fmt.Sprintf("MSR take of item %d, which does not exist", take.Arg1))
		}
		i++
		first := i
		for i < len(steps) && steps[i].Op == OpChooseMSR {
			cf := fmt.Sprintf("%s.steps[%d]", field, i)
			if steps[i].Arg1 < 0 {
				return unsupported(cf+".arg1", fmt.Sprintf("count %d is negative", steps[i].Arg1))
			}
			if steps[i].Arg1 > MaxResultSize {
				return unsupported(cf+".arg1", fmt.Sprintf("count %d exceeds %d", steps[i].Arg1, MaxResultSize))
			}
			i++
		}
		if i >= len(steps) || steps[i].Op != OpEmit {
			return unsupported(fmt.Sprintf("%s.steps[%d]", field, i), "MSR block does not end with emit after choosemsr steps")
		}
		chooses := steps[first:i]
		switch {
		case take.Arg1 >= 0:
			return unsupported(sf+".arg1", "MSR take of a device has no defined stock result")
		case len(chooses) == 0:
			return unsupported(sf, "MSR take of a bucket has no choosemsr step")
		}
		for j, c := range chooses {
			cf := fmt.Sprintf("%s.steps[%d].arg2", field, first+j)
			last := j == len(chooses)-1
			if last && c.Arg2 != 0 {
				return unsupported(cf, "the last choosemsr step of a block must select devices (type 0)")
			}
			if !last && c.Arg2 <= 0 {
				return unsupported(cf, "a choosemsr step before the last must select a bucket type")
			}
		}
		i++ // emit
	}
	return nil
}
