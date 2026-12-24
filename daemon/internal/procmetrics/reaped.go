package procmetrics

// ledger is the CPU already counted for processes that left and that their
// parent's reaped-children time holds, by the group it is reaped as
// (reapedAs).
type ledger map[Group]float64

// owe adds seconds counted for a process of group.
func (l ledger) owe(group Group, seconds float64) { l[group] += seconds }

// settle takes growth, by which the parent's reaped-children time grew since
// the processes in the ledger were counted, and answers the CPU in it that
// was not counted yet, by the group it belongs to.
//
// WHAT WAS NOT COUNTED is what the reaped children used after their last
// sample, so it goes to their groups in proportion to what each was counted
// for. With none owed, only children no sample saw can have used it, and it
// goes to unsampled. The two cannot be told apart when both were reaped
// between the same two samples: the sampled children, which lived longer, are
// then given all of it.
func (l ledger) settle(growth float64, unsampled Group) map[Group]float64 {
	owed := 0.0
	for _, seconds := range l {
		owed += seconds
	}
	rest := growth - owed
	if rest <= 0 {
		return nil
	}
	if len(l) == 0 {
		return map[Group]float64{unsampled: rest}
	}
	out := make(map[Group]float64, len(l))
	for group, seconds := range l {
		share := 1 / float64(len(l))
		if owed > 0 {
			share = seconds / owed
		}
		out[group] = rest * share
	}
	return out
}
