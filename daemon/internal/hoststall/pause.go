package hoststall

import (
	"fmt"
	"syscall"
	"time"

	"zettel/daemon/internal/dlog"
)

// A PAUSE IS A TICK THAT CAME LATE, and its record says which of three things
// held it up (2026-12-26: eleven long holds of the feed's one mutex fell while
// the display was off, and in nine of them the whole daemon wrote nothing, so
// the mutex was held through a pause and no record said so):
//
//   - THE HOST SLEPT: slept_ms, the wall clock's advance beyond the monotonic
//     one, which stops in sleep (sleep.go). A sleep alone is its own record.
//   - THE DAEMON WAS NOT RUN while the host was awake: paused_ms with next to
//     no cpu_ms.
//   - THE DAEMON WAS BUSY, its own threads keeping the monitor waiting:
//     paused_ms with cpu_ms to match.
const (
	// pauseFloor is the least lateness recorded. A pause falls anywhere in a
	// period, so its tick is late by up to a period less than it lasted: every
	// pause of Period and pauseFloor together is recorded, and a shorter one
	// down to pauseFloor when it began close enough to its tick.
	pauseFloor = 100 * time.Millisecond

	// pauseEvery bounds the pause records to one per interval, the next one
	// carrying the count and the longest of those turned away.
	pauseEvery = time.Second
)

// pause is what one late tick, or one that a sleep came before, found.
type pause struct {
	// late is how long past its due time the tick came, on the clock that
	// stops while the host sleeps.
	late time.Duration
	// slept is how long the host slept since the tick before.
	slept time.Duration
	// cpu is the CPU time the daemon used since the tick before.
	cpu time.Duration
	// suppressed and longest are the late ticks turned away since the last
	// one recorded, and the longest of them.
	suppressed int
	longest    time.Duration
}

// pauseLocked answers the pause that ended by the tick at AT, WALL on the wall
// clock, with CPU used by the process so far; false when there was none to
// record.
func (m *Monitor) pauseLocked(at, wall time.Time, cpu time.Duration) (pause, bool) {
	p := pause{late: max(0, at.Sub(m.last)-m.period), cpu: cpu - m.lastCPU}
	if s, ok := sleepBetween(m.last, at, m.lastWall, wall); ok {
		p.slept = s.slept
	}
	if p.late < pauseFloor {
		return p, p.slept > 0
	}
	admitted, suppressed := m.pauses.Admit(at)
	if !admitted {
		m.longest = max(m.longest, p.late)
		return pause{}, false
	}
	p.suppressed, p.longest = suppressed, m.longest
	m.longest = 0
	return p, true
}

// record writes P's one record.
func (m *Monitor) record(p pause) {
	if p.late < pauseFloor {
		m.log.Info("daemon.hoststall.slept", "the host slept; the daemon ran on time either side of it",
			dlog.Context{"slept_ms": p.slept.Milliseconds()})
		return
	}
	m.log.Info("daemon.hoststall.paused", "the whole daemon paused: its monitor's tick came late", dlog.Context{
		"paused_ms": p.late.Milliseconds(), "slept_ms": p.slept.Milliseconds(), "cpu_ms": p.cpu.Milliseconds(),
		"pauses_since_last": p.suppressed, "longest_since_last_ms": p.longest.Milliseconds(),
	})
}

// processCPU answers the CPU time this process has used, on every thread.
func processCPU() time.Duration {
	var used syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &used); err != nil {
		panic(fmt.Sprintf("hoststall: the kernel refused this process its own CPU time: %v", err))
	}
	return time.Duration(used.Utime.Nano() + used.Stime.Nano())
}
