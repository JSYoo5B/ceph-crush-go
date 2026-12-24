package crush

// firstNParams configures a firstn descent.
type firstNParams struct {
	count         int   // results wanted from this bucket
	target        int32 // item type to choose
	tries         uint32
	leafTries     uint32 // attempts of each leaf descent
	localRetries  uint32
	localFallback uint32
	leaf          bool // also choose one device under each chosen item
	varyR         uint32
	stable        bool
}

// firstN chooses up to p.count distinct items of type p.target under root
// and writes them to out from position pos on, never writing more than room
// items. Results whose attempts are exhausted are skipped, so later results
// move up. With p.leaf, leaves receives one device under each chosen item at
// the same position. parentR offsets every attempt value. It returns the
// position after the last written item.
func (e *execution) firstN(root *bucket, p firstNParams, out, leaves []ItemID, pos, room int, parentR uint32) (int, error) {
	rep := pos
	if p.stable {
		rep = 0
	}
	for ; rep < p.count && room > 0; rep++ {
		item, found, err := e.firstNOne(root, p, out, leaves, pos, room, parentR, uint32(rep))
		if err != nil {
			return 0, err
		}
		if !found {
			continue
		}
		out[pos] = item
		pos++
		room--
	}
	return pos, nil
}

// firstNOne makes the attempts for one result of a firstn descent. Each
// attempt descends from root to an item of the target type. A rejected or
// colliding item is retried in the same bucket while the local retry
// settings allow, and otherwise by a new descent from root until the tries
// are exhausted.
func (e *execution) firstNOne(root *bucket, p firstNParams, out, leaves []ItemID, pos, room int, parentR, rep uint32) (ItemID, bool, error) {
	var failures uint32 // all failed attempts for this result
	for {
		in := root
		var local uint32 // failed attempts in the current bucket
		for {
			if err := e.spend(1 + len(in.items) + pos); err != nil {
				return 0, false, err
			}
			r := rep + parentR + failures
			var item ItemID
			rejected, collided := false, false
			if len(in.items) == 0 {
				rejected = true
			} else {
				if p.localFallback > 0 && local >= uint32(len(in.items)>>1) && local > p.localFallback {
					item = e.permutationPick(in, r)
				} else {
					var err error
					if item, err = e.pick(in, r, pos); err != nil {
						return 0, false, err
					}
				}
				itemType := e.itemType(item)
				if itemType != p.target {
					if item >= 0 {
						// Reached a device above the target type.
						return 0, false, nil
					}
					in = e.bucket(item)
					continue
				}
				for _, prev := range out[:pos] {
					if prev == item {
						collided = true
						break
					}
				}
				if !collided && p.leaf {
					if item < 0 {
						var err error
						if rejected, err = e.firstNLeaf(e.bucket(item), p, leaves, pos, room, r); err != nil {
							return 0, false, err
						}
					} else {
						leaves[pos] = item
					}
				}
				if !rejected && !collided && itemType == 0 {
					rejected = e.isOut(item)
				}
			}
			if !rejected && !collided {
				return item, true, nil
			}
			failures++
			local++
			switch {
			case collided && local <= p.localRetries:
				continue // retry in the same bucket
			case p.localFallback > 0 && local <= uint32(len(in.items))+p.localFallback:
				continue // search the same bucket exhaustively
			case failures < p.tries:
				// Descend again from root.
			default:
				return 0, false, nil
			}
			break
		}
	}
}

// firstNLeaf chooses one device under bucket b for the result at pos of a
// chooseleaf step and reports whether it failed. r is the attempt value of
// the enclosing choice; chooseleaf_vary_r decides how much of it feeds the
// leaf descent.
func (e *execution) firstNLeaf(b *bucket, p firstNParams, leaves []ItemID, pos, room int, r uint32) (bool, error) {
	var subR uint32
	if p.varyR > 0 {
		subR = uint32(int32(r) >> (p.varyR - 1))
	}
	lp := firstNParams{
		count:         pos + 1,
		target:        0,
		tries:         p.leafTries,
		localRetries:  p.localRetries,
		localFallback: p.localFallback,
		varyR:         p.varyR,
		stable:        p.stable,
	}
	if p.stable {
		lp.count = 1
	}
	end, err := e.firstN(b, lp, leaves, nil, pos, room, subR)
	if err != nil {
		return false, err
	}
	return end <= pos, nil
}

// indepParams configures an indep descent.
type indepParams struct {
	count     int   // the step count, which spaces the attempt values
	target    int32 // item type to choose
	tries     uint32
	leafTries uint32
	leaf      bool
}

// indep fills every position of out with a distinct item of type p.target
// under root, or with None when the position cannot be filled. Positions are
// stable: a failure leaves a hole instead of moving later results. Each
// round retries only open positions. With p.leaf, leaves receives one
// device under each chosen item at the same position.
func (e *execution) indep(root *bucket, p indepParams, out, leaves []ItemID, parentR uint32) error {
	return e.indepAt(root, p, out, leaves, 0, parentR)
}

// indepAt uses pos as the base for the retry sequence and weight set.
// A recursive leaf selection inherits its parent slot as the new base.
func (e *execution) indepAt(root *bucket, p indepParams, out, leaves []ItemID, pos int, parentR uint32) error {
	for i := range out {
		out[i] = undefinedItem
		if leaves != nil {
			leaves[i] = undefinedItem
		}
	}
	open := len(out)
	for round := uint32(0); open > 0 && round < p.tries; round++ {
		for slot := range out {
			if out[slot] != undefinedItem {
				continue
			}
			filled, err := e.indepSlot(root, p, out, leaves, pos, slot, parentR, round)
			if err != nil {
				return err
			}
			if filled {
				open--
			}
		}
	}
	for i := range out {
		if out[i] == undefinedItem {
			out[i] = None
		}
		if leaves != nil && leaves[i] == undefinedItem {
			leaves[i] = None
		}
	}
	return nil
}

// indepSlot makes one attempt for position slot in a round. It reports
// whether the position was decided, either with an item or permanently as
// None.
func (e *execution) indepSlot(root *bucket, p indepParams, out, leaves []ItemID, pos, slot int, parentR, round uint32) (bool, error) {
	in := root
	for {
		if err := e.spend(1 + len(in.items) + len(out)); err != nil {
			return false, err
		}
		r := uint32(pos+slot) + parentR
		if in.alg == Uniform && uint32(len(in.items))%uint32(p.count) == 0 {
			r += uint32(p.count+1) * round
		} else {
			r += uint32(p.count) * round
		}
		if len(in.items) == 0 {
			return false, nil
		}
		item, err := e.pick(in, r, pos)
		if err != nil {
			return false, err
		}
		itemType := e.itemType(item)
		if itemType != p.target {
			if item >= 0 {
				// Reached a device above the target type: a permanent hole.
				out[slot] = None
				if leaves != nil {
					leaves[slot] = None
				}
				return true, nil
			}
			in = e.bucket(item)
			continue
		}
		for _, prev := range out {
			if prev == item {
				return false, nil
			}
		}
		if p.leaf {
			if item < 0 {
				lp := indepParams{count: p.count, target: 0, tries: p.leafTries}
				if err := e.indepAt(e.bucket(item), lp, leaves[slot:slot+1], nil, pos+slot, r); err != nil {
					return false, err
				}
				if leaves[slot] == None {
					return false, nil
				}
			} else {
				leaves[slot] = item
			}
		}
		if itemType == 0 && e.isOut(item) {
			return false, nil
		}
		out[slot] = item
		return true, nil
	}
}
