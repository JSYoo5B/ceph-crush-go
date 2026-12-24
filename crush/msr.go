package crush

import "fmt"

// maxMSRWidth bounds the product of the choosemsr counts of one block.
const maxMSRWidth = 1 << 20

// msrRun holds the state of one MSR rule execution.
//
// An MSR rule is a sequence of blocks, each a take step, choosemsr steps and
// an emit step. A block owns a contiguous range of result positions, as wide
// as the product of its counts (a count of 0 means the result size), cut to
// the result size. The block is descended repeatedly, up to msr_descents
// times, until every position of its range is filled. Each descent walks the
// choosemsr steps depth first: a step splits its range into equal strides,
// one per chosen item, and the next step fills each stride under its item.
// The items chosen by a step for a stride are remembered across descents, so
// a stride keeps its item while its positions are still open, and an item
// chosen for one stride is not chosen for another.
type msrRun struct {
	*execution
	r              *rule
	size           int // the result size
	descents       uint32
	collisionTries uint32
	out            []ItemID
	filled         int // number of results emitted
	firstN         bool
	// used[k][i] is the item step k of the current block chose for the
	// stride holding position i, or undefinedItem.
	used [][]ItemID
}

func (e *execution) runMSR(r *rule, numRep int) ([]ItemID, error) {
	m := &msrRun{
		execution:      e,
		r:              r,
		size:           numRep,
		descents:       e.m.tunables.MSRDescents,
		collisionTries: e.m.tunables.MSRCollisionTries,
		out:            make([]ItemID, numRep),
		firstN:         r.typ == MSRFirstN,
	}
	for i := range m.out {
		m.out[i] = None
	}
	steps := r.steps
	i := 0
	for ; i < len(steps); i++ {
		switch steps[i].Op {
		case OpSetMSRDescents:
			m.descents = uint32(steps[i].Arg1)
			continue
		case OpSetMSRCollisionTries:
			m.collisionTries = uint32(steps[i].Arg1)
			continue
		}
		break
	}
	start := 0 // first position of the next block
	for i < len(steps) {
		take := steps[i]
		end := i + 1
		for steps[end].Op != OpEmit {
			end++
		}
		if err := m.block(ItemID(take.Arg1), steps[i+1:end], start, &start); err != nil {
			return nil, err
		}
		i = end + 1
	}
	if m.firstN {
		return m.out[:m.filled], nil
	}
	return m.out, nil
}

// block runs one MSR block whose take selects bucket take, starting at
// position start, and advances *next past its range.
func (m *msrRun) block(take ItemID, chooses []Step, start int, next *int) error {
	width := uint64(1)
	for _, c := range chooses {
		width *= uint64(m.count(c))
		if width > maxMSRWidth {
			return unsupported(fmt.Sprintf("rule %d", m.r.id), fmt.Sprintf("MSR block width exceeds %d", maxMSRWidth))
		}
	}
	end := min(start+int(width), m.size)
	m.used = m.used[:0]
	if err := m.spend(len(chooses) * m.size); err != nil {
		return err
	}
	for range chooses {
		v := make([]ItemID, m.size)
		for i := range v {
			v[i] = undefinedItem
		}
		m.used = append(m.used, v)
	}
	limit := m.filled + (end - start)
	root := m.bucket(take)
	for descent := uint32(0); descent < m.descents && m.filled < limit; descent++ {
		if _, err := m.choose(root, chooses, 0, int(width), start, end, descent); err != nil {
			return err
		}
	}
	*next = end
	return nil
}

// count returns the number of strides a choosemsr step makes.
func (m *msrRun) count(c Step) int {
	if c.Arg1 == 0 {
		return m.size
	}
	return int(c.Arg1)
}

func (m *msrRun) emit(position int, item ItemID) {
	if m.firstN {
		m.out[m.filled] = item
	} else {
		m.out[position] = item
	}
	m.filled++
}

// choose runs step k of the block over the positions [start, end), which
// lie in a range of width positions under bucket b, and returns the number
// of results it emitted.
func (m *msrRun) choose(b *bucket, chooses []Step, k, width, start, end int, descent uint32) (int, error) {
	step := chooses[k]
	strides := m.count(step)
	if err := m.spend(strides + end - start); err != nil {
		return 0, err
	}
	strideLen := width / strides
	leafVec := m.used[len(m.used)-1]
	used := m.used[k]
	// undo[s] is an item chosen for stride s in this pass that produced no
	// result and was not chosen for it before; it is forgotten when the pass
	// ends.
	undo := make([]ItemID, strides)
	for i := range undo {
		undo[i] = undefinedItem
	}
	emitted := 0
	stride := 0
	for sStart := start; sStart < end; sStart, stride = sStart+strideLen, stride+1 {
		sEnd := min(sStart+strideLen, end)
		if complete(leafVec[sStart:sEnd]) {
			continue
		}
		candidate, found := undefinedItem, false
		for try := uint32(0); try < m.collisionTries; try++ {
			err := m.spend(end - start)
			if err != nil {
				return 0, err
			}
			if candidate, err = m.descend(b, step.Arg2, descent, try, stride); err != nil {
				return 0, err
			}
			if allowed(used, start, end, sStart, sEnd, candidate) {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		if k == len(chooses)-1 {
			// The last step chooses devices; NewMap guarantees a stride of
			// one position here.
			if candidate < 0 {
				return 0, unsupported(fmt.Sprintf("rule %d", m.r.id), "MSR device step reached a bucket")
			}
			if m.isOut(candidate) {
				continue
			}
			if _, err := m.remember(used, sStart, sEnd, candidate); err != nil {
				return 0, err
			}
			m.emit(sStart, candidate)
			emitted++
			continue
		}
		if candidate >= 0 {
			// The pinned release indexes the bucket array with a device ID here.
			return 0, unsupported(fmt.Sprintf("rule %d", m.r.id), "MSR bucket step reached a device")
		}
		n, err := m.choose(m.bucket(candidate), chooses, k+1, strideLen, sStart, sEnd, descent)
		if err != nil {
			return 0, err
		}
		added, err := m.remember(used, sStart, sEnd, candidate)
		if err != nil {
			return 0, err
		}
		if added && n == 0 {
			undo[stride] = candidate
		} else {
			emitted += n
		}
	}
	stride = 0
	for sStart := start; sStart < end; sStart, stride = sStart+strideLen, stride+1 {
		if undo[stride] != undefinedItem {
			forget(used, sStart, min(sStart+strideLen, end))
		}
	}
	return emitted, nil
}

// descend walks down from bucket b until it reaches a device or a bucket of
// type target. The attempt value encodes the descent, the stride and the
// collision try; the stride also selects the choose_args weight set.
func (m *msrRun) descend(b *bucket, target int32, descent, try uint32, stride int) (ItemID, error) {
	r := (descent*uint32(m.size)+uint32(stride))<<16 + try
	for {
		if err := m.spend(1 + len(b.items)); err != nil {
			return 0, err
		}
		if len(b.items) == 0 {
			// The pinned release asserts on an empty bucket here.
			return 0, unsupported(b.field(), "MSR descent reached an empty bucket")
		}
		item, err := m.pick(b, r, stride)
		if err != nil {
			return 0, err
		}
		if item >= 0 {
			return item, nil
		}
		b = m.bucket(item)
		if int32(b.typ) == target {
			return item, nil
		}
	}
}

// complete reports whether every position has a device.
func complete(v []ItemID) bool {
	for _, item := range v {
		if item == undefinedItem {
			return false
		}
	}
	return true
}

// allowed reports whether candidate may fill the stride [sStart, sEnd): it
// may if it already holds a position of that stride, and otherwise only if
// it holds no position of [start, end).
func allowed(used []ItemID, start, end, sStart, sEnd int, candidate ItemID) bool {
	for i := start; i < end; i++ {
		if used[i] == candidate {
			return i >= sStart && i < sEnd
		}
	}
	return true
}

// remember records candidate in the first free entry of the stride and
// reports whether it was new. A stride keeps an item only while it holds a
// result of the stride, plus the one item of the current pass, so it never
// needs more entries than positions; the error guards that invariant.
func (m *msrRun) remember(used []ItemID, sStart, sEnd int, candidate ItemID) (bool, error) {
	for i := sStart; i < sEnd; i++ {
		switch used[i] {
		case candidate:
			return false, nil
		case undefinedItem:
			used[i] = candidate
			return true, nil
		}
	}
	return false, unsupported(fmt.Sprintf("rule %d", m.r.id), "MSR stride holds more items than positions")
}

// forget removes the last recorded item of the stride, which is the item the
// current pass added.
func forget(used []ItemID, sStart, sEnd int) {
	for i := sEnd - 1; i >= sStart; i-- {
		if used[i] != undefinedItem {
			used[i] = undefinedItem
			return
		}
	}
}
