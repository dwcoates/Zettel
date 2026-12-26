package hoststall

import "time"

// THE HOST'S SLEEP IS READ OFF ITS TWO CLOCKS. Go's monotonic clock stops
// while a Mac sleeps (the runtime reads mach_absolute_time) and the wall
// clock does not, so between two ticks the wall clock advances further than
// the monotonic one by exactly the time slept between them. A person's
// editor has only the wall clock, so a stall it reports may be sleep; Slept
// says how much of it was. A wall clock set forward is counted as well,
// rightly: it lengthened the editor's measurement by the same amount.

const (
	// sleepFloor is the least wall time beyond the monotonic clock's that is
	// counted as sleep: above the two clocks' ordinary drift over one period
	// (a clock slewed at the kernel's limit of 500 parts per million moves
	// 0.125ms in 250ms), and well under the 50ms of the shortest stall the
	// editor reports.
	sleepFloor = 20 * time.Millisecond

	// sleepsKept is how long a sleep is remembered. The editor reports a stall
	// within seconds of the daemon it is linked to answering, so a day covers
	// every report that waits out an outage.
	sleepsKept = 24 * time.Hour

	// spanSlack is how much shorter than a sleep a span can be and still
	// hold all of it: the editor measures a stall from one 100ms interval of
	// its sampler after the last run, and a host can fall asleep in that
	// interval, with room for what both clocks round.
	spanSlack = 150 * time.Millisecond
)

// sleep is one advance of the wall clock past the monotonic one: slept
// somewhere between two readings of the wall clock.
type sleep struct {
	from, to time.Time
	slept    time.Duration
}

// sleepBetween answers the sleep between two readings of the clocks, or false
// when the clocks kept together. A wall clock set back is no sleep.
func sleepBetween(last, at, lastWall, atWall time.Time) (sleep, bool) {
	slept := atWall.Sub(lastWall) - at.Sub(last)
	if slept < sleepFloor {
		return sleep{}, false
	}
	return sleep{from: lastWall, to: atWall, slept: slept}, true
}

// noteSleepLocked records the sleep that ended by the tick at AT, WALL on the
// wall clock, and forgets those older than sleepsKept.
func (m *Monitor) noteSleepLocked(at, wall time.Time) {
	if s, ok := sleepBetween(m.last, at, m.lastWall, wall); ok {
		m.sleeps = append(m.sleeps, s)
	}
	kept := 0
	for kept < len(m.sleeps) && wall.Sub(m.sleeps[kept].to) > sleepsKept {
		kept++
	}
	m.sleeps = m.sleeps[kept:]
}

// Slept answers how much of the time between FROM and TO, two instants of the
// wall clock, the host slept, including a sleep it has only just woken from
// and no tick has seen. A sleep from before the monitor was made is not known
// and is not counted.
func (m *Monitor) Slept(from, to time.Time) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	at := m.clock.Now()
	sleeps := m.sleeps
	if s, ok := sleepBetween(m.last, at, m.lastWall, m.wall(at)); ok {
		sleeps = append(sleeps[:len(sleeps):len(sleeps)], s)
	}
	var total time.Duration
	for _, s := range sleeps {
		total += s.within(from, to)
	}
	return total
}

// within answers how much of the sleep the span from FROM to TO held. When in
// its period the host slept is not known, only that the editor, asleep with
// it, began and ended nothing meanwhile: so a span long enough to hold the
// sleep held it, and a shorter one held only what the period's time awake
// leaves no other room for. A daemon held up after a wake sees a period longer
// than the sleep, and a stall the editor had in it by itself stays a stall,
// unless it was as long as the sleep.
func (s sleep) within(from, to time.Time) time.Duration {
	shared := earlier(to, s.to).Sub(later(from, s.from))
	if shared <= 0 {
		return 0
	}
	if shared >= s.slept-spanSlack {
		return min(shared, s.slept)
	}
	awake := s.to.Sub(s.from) - s.slept
	return max(0, shared-awake)
}

// wallOf answers T on the wall clock alone, its monotonic reading stripped.
func wallOf(t time.Time) time.Time { return t.Round(0) }

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
