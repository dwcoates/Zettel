package worktreereap

import (
	"context"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
)

// running is one schedule run on its own goroutine.
type running struct {
	cancel   context.CancelFunc
	finished chan struct{}
	err      error
}

// startRun runs the schedule and stops it when the test ends.
func startRun(t *testing.T, r *Reaper) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	run := &running{cancel: cancel, finished: make(chan struct{})}
	go func() {
		run.err = r.Run(ctx)
		close(run.finished)
	}()
	t.Cleanup(func() {
		cancel()
		<-run.finished
	})
	return run
}

// sweepsFinished counts the sweep summaries recorded.
func sweepsFinished(w *world) int {
	n := 0
	for _, r := range w.records("info", opSweep) {
		if r.Message == "the sweep finished" {
			n++
		}
	}
	return n
}

func TestTheFirstSweepWaitsTheStartDelay(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	r := w.reaper()

	// Act.
	startRun(t, r)

	// Assert.
	if got := w.clock.NextAsked(); got != DefaultStartDelay {
		t.Fatalf("the first wait = %v, want the start delay %v", got, DefaultStartDelay)
	}
}

func TestTheStartDelaysExpirySweeps(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	repo := w.addRepo("repo")
	dir := w.addTree(repo, tree{name: "landed"})
	startRun(t, w.reaper())
	w.clock.NextAsked()

	// Act.
	w.clock.Advance(DefaultStartDelay)
	w.clock.NextAsked() // the next wait is asked for once the sweep is over

	// Assert.
	if !w.git.saw("remove " + dir) {
		t.Fatalf("git calls = %v, want the start sweep to have removed %s", w.git.called(), dir)
	}
}

func TestEverySweepAfterTheFirstWaitsTheCadence(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	startRun(t, w.reaper())
	w.clock.NextAsked()

	// Act: the schedule looks again an hour on and a day on.
	w.clock.Advance(DefaultStartDelay)
	w.clock.NextAsked()
	w.clock.Advance(time.Hour)
	w.clock.NextAsked()
	hourOn := sweepsFinished(w)
	w.clock.AdvanceTo(now.Add(DefaultStartDelay + DefaultEvery))
	w.clock.NextAsked()

	// Assert.
	if dayOn := sweepsFinished(w); hourOn != 1 || dayOn != 2 {
		t.Fatalf("sweeps finished = %d an hour on and %d a day on, want 1 and 2", hourOn, dayOn)
	}
}

func TestAFailedSweepDoesNotEndTheSchedule(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.registry.reposErr = errScripted
	startRun(t, w.reaper())
	w.clock.NextAsked()
	w.clock.Advance(DefaultStartDelay)
	w.clock.NextAsked()

	// Act: the registry answers again a day on.
	w.registry.reposErr = nil
	w.clock.AdvanceTo(now.Add(DefaultStartDelay + DefaultEvery))
	w.clock.NextAsked()

	// Assert.
	if got := sweepsFinished(w); got != 1 {
		t.Fatalf("sweeps finished = %d, want the one after the failure", got)
	}
}

// TestWhichSweepsAreTheDaysSweep says which sweeps push the schedule's next one
// a cadence on: a start two hours after one of them does not sweep again.
func TestWhichSweepsAreTheDaysSweep(t *testing.T) {
	stopped, stop := context.WithCancel(context.Background())
	stop()
	tests := []struct {
		name string
		ctx  context.Context
		opts Options
		want bool
	}{
		{"a full sweep", context.Background(), Options{}, true},
		{"a forced one a person asked for", context.Background(), Options{Force: true}, true},
		{"a dry run is not", context.Background(), Options{DryRun: true}, false},
		{"a start's closed-workspace pass is not", context.Background(), Options{ClosedOnly: true}, false},
		{"one that was stopped is not", stopped, Options{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWorld(t)
			_, _ = w.reaper().SweepWith(tt.ctx, tt.opts)
			before := sweepsFinished(w)
			w.clock.AdvanceTo(now.Add(2 * time.Hour))

			// Act.
			startRun(t, w.reaper())
			w.clock.EndNext()
			w.clock.NextAsked()

			// Assert.
			if swept := sweepsFinished(w) > before; swept == tt.want {
				t.Fatalf("the start swept again: %v, want %v", swept, !tt.want)
			}
		})
	}
}

func TestTheScheduleEndsWithItsContext(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	run := startRun(t, w.reaper())
	w.clock.NextAsked()

	// Act.
	run.cancel()
	<-run.finished

	// Assert.
	if !errors.Is(run.err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", run.err)
	}
}

func TestTheStartSweepsClosedWorkspacesTreesBeforeTheFirstWait(t *testing.T) {
	// Arrange: a closed workspace's expired tree, and a landed tree only a
	// full sweep takes.
	w, closed, landed := closedOnlyWorld(t)

	// Act.
	startRun(t, w.reaper())
	w.clock.NextAsked() // the first wait is asked for once the start's sweep is over

	// Assert.
	if !w.git.saw("remove "+closed) || w.git.saw("remove "+landed) {
		t.Fatalf("git calls = %v, want the closed workspace's tree taken at the start and the landed tree left for the first full sweep", w.git.called())
	}
}

func TestAStartSweepThatFailsDoesNotEndTheSchedule(t *testing.T) {
	// Arrange: the registry cannot be read at the start.
	w := newWorld(t)
	w.registry.reposErr = errors.New("the registry is locked")

	// Act.
	startRun(t, w.reaper())

	// Assert: the schedule goes on to its first wait.
	if got := w.clock.NextAsked(); got != DefaultStartDelay {
		t.Fatalf("the first wait = %v, want the start delay %v", got, DefaultStartDelay)
	}
}

func TestTheScheduleIsSaidOnceASweepCanBeAskedFor(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	r := w.reaper()

	// Act.
	startRun(t, r)
	said, err := w.log.Await(context.Background(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opRun, Message: "the landed-worktree reaper is scheduled"})
	if err != nil {
		t.Fatalf("await the schedule's record: %v", err)
	}
	_, asked := r.SweepWith(context.Background(), Options{})

	// Assert.
	if asked != nil {
		t.Fatalf("the sweep asked for at the record = %v, want it run", asked)
	}
	if said.Context["start_delay"] != DefaultStartDelay.String() || said.Context["every"] != DefaultEvery.String() {
		t.Fatalf("record = %v, want the schedule's delay and cadence", said.Context)
	}
}
