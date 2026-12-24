package server

import (
	"errors"
	"fmt"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/procmetrics"
	"zettel/daemon/internal/restarttiming"
	"zettel/daemon/internal/runtimemetrics"

	zettelv1 "zettel/proto/zettel/v1"
)

// ProcessAges answers how long the host has been awake since a process
// started, and the wall-clock instant it read that at (procmetrics.Kernel);
// procmetrics.ErrGone once the process exited.
type ProcessAges interface {
	AwakeAge(pid int) (awake time.Duration, readAt time.Time, err error)
}

// AN EDITOR'S STARTUP IS TIMED ON THE WALL CLOCK, the only clock the kernel's
// start of a process, Emacs and a page share. A host that slept during the
// startup, or whose clock was set forward or back, stretches every milestone
// after it by as much: a Mac that booted 14 hours slow and was then set right
// recorded a startup of 50,160 seconds (2026-12-20). The daemon may not have
// been running then, so it asks the kernel afterwards: the process's age on
// the wall clock and the time the host was awake since its start differ by
// exactly what was slept or set.
const (
	// startupClockFloor is the least difference that says so. It is far above
	// the moment between the kernel's two reads, and it is a third of the
	// narrowest bucket above one second (1 to 1.3).
	startupClockFloor = 100 * time.Millisecond
	// clockDriftPPM is how far the wall clock may run from the awake host's as
	// it is kept right, in millionths of the process's age, which is no step: an
	// editor whose report waited hours for a daemon is still a measurement. It
	// drifted 66ms over 6 hours when measured, about 3 millionths (2026-12-24);
	// 500 is the most the kernel's own discipline of the clock allows. So the
	// longer a report waited, the larger a step it can hide: 1.9s after an hour.
	clockDriftPPM = 500
)

// startupClockHeld answers whether the wall clock ran as the awake host did
// over the life of a process that is AWAKE old and, by the wall clock, WALL.
func startupClockHeld(wall, awake time.Duration) bool {
	return (wall - awake).Abs() <= startupClockFloor+awake/1_000_000*clockDriftPPM
}

// validateStartupTimeline checks a reported startup, naming the field it
// refuses, and answers its milestones as they are recorded: none for no
// timeline, which is an editor with nothing of its startup to report.
func validateStartupTimeline(t *zettelv1.EditorStartupTimeline) ([]restarttiming.Observation, error) {
	const field = "editor_startup_timeline"
	switch {
	case t == nil:
		return nil, nil
	case t.GetPid() <= 0:
		return nil, invalid(field+".pid", fmt.Sprintf("%d is no process", t.GetPid()))
	case t.GetStartedAtMs() <= 0:
		return nil, invalid(field+".started_at_ms", fmt.Sprintf("%d is no start of a process", t.GetStartedAtMs()))
	case len(t.GetMilestones()) == 0:
		return nil, invalid(field+".milestones", "a startup with no milestone says nothing")
	}
	out := make([]restarttiming.Observation, len(t.GetMilestones()))
	for i, m := range t.GetMilestones() {
		o, err := runtimemetrics.ValidateEditorStartup(m)
		if err != nil {
			return nil, invalid(fmt.Sprintf("%s.milestones[%d]", field, i), err.Error())
		}
		out[i] = o
	}
	return out, nil
}

// recordEditorStartup records MILESTONES, TIMELINE's own, or none of them: a
// startup whose clock did not hold is no measurement, and what the clock was
// off by cannot be taken out of it, as nothing says which milestones it fell
// before. Every outcome is recorded with the milestones it was about.
func (s *server) recordEditorStartup(rpc string, timeline *zettelv1.EditorStartupTimeline, milestones []restarttiming.Observation) {
	if timeline == nil {
		return
	}
	seconds := make(map[string]float64, len(milestones))
	for _, o := range milestones {
		seconds[o.Phase()] = o.Seconds()
	}
	ctx := dlog.Context{"milestones": seconds, "pid": timeline.GetPid()}
	awake, readAt, err := s.deps.ProcessAges.AwakeAge(int(timeline.GetPid()))
	wall := readAt.Sub(time.UnixMilli(timeline.GetStartedAtMs()))
	switch {
	case errors.Is(err, procmetrics.ErrGone):
		s.log.Info(rpc, "the editor exited before its startup's clock could be checked; none of the startup is recorded", ctx)
		return
	case err != nil:
		ctx["error"] = err.Error()
		s.log.Error(rpc, "the kernel did not say how long the editor has been awake; none of its startup is recorded", ctx)
		return
	case !startupClockHeld(wall, awake):
		ctx["wall_seconds"], ctx["awake_seconds"] = wall.Seconds(), awake.Seconds()
		s.log.Info(rpc, "the host slept or its clock was set since the editor started; none of the startup is recorded", ctx)
		return
	}
	for _, o := range milestones {
		s.deps.Latencies.ObserveRestart(o)
	}
	s.log.Info(rpc, "recorded the editor's startup milestones", ctx)
}
