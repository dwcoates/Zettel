// Package verdict decides whether a finished unit passed.
//
// ITS CODE IS PART OF EVERY UNIT'S REUSE KEY (reuse.runnerCode), so a changed
// rule judges every unit again instead of reusing passes the old rule gave.
// It imports nothing, so nothing else of the runner moves those keys: a rule
// that turns a unit's end into a pass or a failure belongs here, never in the
// runner's loop. A rule about how its process ended belongs in package
// unitproc, and one about what it must report in package unitout, which those
// keys hold too.
//
// Three readers lie outside all three, because only a unit that imports their
// package writes what they read, and such a unit's key holds it already:
// testenv's of the phases' CPU and of the log records, and the timer census's
// of the waits that ran out, with its rule of how long one may be
// (census.Refuse). That covers a rule
// about what was written, never one about a unit that wrote nothing, which
// belongs in unitout.
package verdict

// Verdict is how a unit is judged, and the exit status it is reported with.
type Verdict struct {
	Passed bool
	Exit   int
}

// Exited judges a unit by how its process ended: a zero exit passed, unless
// the unit was killed at its time limit. A process that could not be waited
// for (waitErr) failed, whatever it answered.
func Exited(exit int, timedOut bool, waitErr error) Verdict {
	switch {
	case timedOut:
		return Verdict{Exit: exit}
	case waitErr != nil:
		return Verdict{Exit: -1}
	}
	return Verdict{Passed: exit == 0, Exit: exit}
}

// Reported judges a unit by what it had to report (its item and test timings,
// the CPU of its phases), which the runner read with err: one that passed but
// reported what the runner cannot read broke its suite's promise and failed.
// A failed one stays as it was, since it may have stopped before reporting.
func (v Verdict) Reported(err error) Verdict {
	if v.Passed && err != nil {
		return Verdict{Exit: 1}
	}
	return v
}

// RanNamed judges a unit narrowed to named tests, which ran count of them: a
// selection that runs nothing fails.
func (v Verdict) RanNamed(count int) Verdict {
	if v.Passed && count == 0 {
		return Verdict{Exit: 1}
	}
	return v
}

// OfUnit judges a unit of several processes (a package's chunks, its build
// and its checks) for its reuse record: RAN of them ended, FAILED says one of
// those did not pass, and CUT that one never ran. JUDGED is false when that is
// no outcome of the unit: nothing of it ran, or some never did and none
// failed.
func OfUnit(ran int, failed, cut bool) (passed, judged bool) {
	if ran == 0 || (cut && !failed) {
		return false, false
	}
	return !failed, true
}
