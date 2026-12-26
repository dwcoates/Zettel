package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/boot"
	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/features"
	"zettel/daemon/internal/holderensure"
	"zettel/daemon/internal/server"
	"zettel/daemon/internal/wsm"
	"zettel/logging/profiling"
)

// theWholeExit is the daemon's exit written out a second time, by hand, so a
// step that moves in exitOrder fails here.
const theWholeExit = "drain_merges join_landings join_starts join_queue join_loops join_link_tellings server_close stop_merge_notices " +
	"close_watchers close_banners close_headless settle_roster close_roster_writes close_pace_writes end_spent_schedule stop_serving metrics_close " +
	"state_close addr_withdraw accept_close life_release claim_close stop_profiling close_boot_window " +
	"metrics_close_without_state pprof_close disarm_goroutine_dump report_teardown record_end close_log"

// theTimedExit is the part of theWholeExit the teardown's record reports.
const theTimedExit = "drain_merges join_landings join_starts join_queue join_loops join_link_tellings server_close stop_merge_notices " +
	"close_watchers close_banners close_headless settle_roster close_roster_writes close_pace_writes end_spent_schedule metrics_close " +
	"state_close addr_withdraw accept_close life_release claim_close"

// recordedExit is an exit with the steps STEPS armed, each recording its name
// in ran as it runs, armed in the order given.
func recordedExit(steps []string, ran *[]string) *exitSteps {
	e := newExitSteps(newTeardownClock(dlog.NewTestLogger()), nil)
	for _, name := range steps {
		e.arm(exitStep(name), func() { *ran = append(*ran, name) })
	}
	return e
}

// timedNames are the steps E's clock timed, in the order they ran.
func timedNames(e *exitSteps) []string {
	var names []string
	for _, s := range e.clock.steps {
		names = append(names, s.name)
	}
	return names
}

func TestTheExitRunsItsArmedStepsInTheDeclaredOrder(t *testing.T) {
	whole := strings.Fields(theWholeExit)
	backward := slices.Clone(whole)
	slices.Reverse(backward)
	tests := []struct {
		name  string
		armed []string
		want  string
	}{
		{name: "every step, armed in the order they run", armed: whole, want: theWholeExit},
		{name: "every step, armed the other way round", armed: backward, want: theWholeExit},
		{name: "a boot that failed half way runs only what it armed", armed: []string{"close_log", "record_end", "life_release", "claim_close"},
			want: "life_release claim_close record_end close_log"},
		{name: "a step left out between two is passed over", armed: []string{"close_watchers", "settle_roster"}, want: "close_watchers settle_roster"},
		{name: "nothing armed runs nothing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var ran []string
			e := recordedExit(tt.armed, &ran)

			// Act
			e.run()

			// Assert
			if got := strings.Join(ran, " "); got != tt.want {
				t.Fatalf("the exit ran\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestTheExitTimesTheStepsItsRecordReports(t *testing.T) {
	// Arrange
	var ran []string
	e := recordedExit(strings.Fields(theWholeExit), &ran)

	// Act
	e.run()

	// Assert
	if got := strings.Join(timedNames(e), " "); got != theTimedExit {
		t.Fatalf("the teardown timed\n%s\nwant\n%s", got, theTimedExit)
	}
}

// TestTheExitKeepsEveryReasonForItsOrder holds the order to the reasons it was
// settled by, one pair of steps each, so a reorder that breaks one is told
// which.
func TestTheExitKeepsEveryReasonForItsOrder(t *testing.T) {
	tests := []struct {
		name          string
		first, second exitStep
	}{
		{"a drained merge submits its brief to a prompt queue still running", exitDrainMerges, exitJoinQueue},
		{"the merges drain before the landings are joined", exitDrainMerges, exitJoinLandings},
		{"the merges drain before the session starts are joined", exitDrainMerges, exitJoinStarts},
		{"the merges drain with the loops still running", exitDrainMerges, exitJoinLoops},
		{"a landing's deploy records its end before the log closes", exitJoinLandings, exitCloseLog},
		{"a landing's deploy writes the state client", exitJoinLandings, exitStateClose},
		{"a detached start reads the state client", exitJoinStarts, exitStateClose},
		{"the queue's work reads the state client", exitJoinQueue, exitStateClose},
		{"no loop pushes into a closed surface", exitJoinLoops, exitServerClose},
		{"no loop runs under the watchers' close", exitJoinLoops, exitCloseWatchers},
		{"a loop reads the state client", exitJoinLoops, exitStateClose},
		{"no loop pushes into the surface a link's telling is ended by closing", exitJoinLoops, exitJoinLinkTellings},
		{"a link's telling changes the roster before the roster settles", exitJoinLinkTellings, exitSettleRoster},
		{"a link's telling reads the state client", exitJoinLinkTellings, exitStateClose},
		{"the merges finish before the watchers close", exitDrainMerges, exitCloseWatchers},
		{"a merge at its terminal writes the state client", exitDrainMerges, exitStateClose},
		{"a landing inside the drain is still told", exitDrainMerges, exitStopMergeNotices},
		{"a pending notice is delivered before the watchers close", exitStopMergeNotices, exitCloseWatchers},
		{"a watcher's sinks read the state client", exitCloseWatchers, exitStateClose},
		{"no turn end raises a banner after the banners close", exitCloseWatchers, exitCloseBanners},
		{"a banner's summary in flight is a stand-down, not a failed call", exitCloseBanners, exitCloseHeadless},
		{"no loop asks a headless process once they end", exitJoinLoops, exitCloseHeadless},
		{"the queue asks no headless process once they end", exitJoinQueue, exitCloseHeadless},
		{"no session start asks a headless process once they end", exitJoinStarts, exitCloseHeadless},
		{"the fleet's close posts the roster edges the settle waits for", exitCloseWatchers, exitSettleRoster},
		{"the roster settles after the last of what changes it", exitCloseBanners, exitSettleRoster},
		{"a posted change reaches its writer before the writer closes", exitSettleRoster, exitCloseRosterWrites},
		{"the roster's held writes reach an open state client", exitCloseRosterWrites, exitStateClose},
		{"the fleet's close settles the blocks the pacer measures", exitCloseWatchers, exitClosePaceWrites},
		{"the pacer's held writes reach an open state client", exitClosePaceWrites, exitStateClose},
		{"the spent schedule is cleared from an open state client", exitEndSpentSchedule, exitStateClose},
		{"the last metrics push reads the state client", exitMetricsClose, exitStateClose},
		{"the advertisement comes down before the daemon stops accepting", exitAddrWithdraw, exitAcceptClose},
		{"the advertisement comes down while the claim is held", exitAddrWithdraw, exitClaimClose},
		{"a replacement holds the claim only once this daemon accepts nothing", exitAcceptClose, exitClaimClose},
		{"an accept pump records its end before the log closes", exitAcceptClose, exitCloseLog},
		{"a replacement writes the state client once the claim is free", exitStateClose, exitClaimClose},
		{"a newer daemon sees this one while it can touch the state database", exitStateClose, exitLifeRelease},
		{"a replacement finds no life lock of a daemon that finished", exitLifeRelease, exitClaimClose},
		{"the profiling surface serves until the daemon is gone", exitClaimClose, exitPprofClose},
		{"a wedged exit can still dump its goroutines", exitClaimClose, exitDisarmGoroutineDump},
		{"the teardown's record holds every step it times", exitClaimClose, exitReportTeardown},
		{"the process's end is the last record", exitReportTeardown, exitRecordEnd},
		{"the process's end is recorded before the log closes", exitRecordEnd, exitCloseLog},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var ran []string
			e := recordedExit([]string{string(tt.second), string(tt.first)}, &ran)

			// Act
			e.run()

			// Assert
			if want := []string{string(tt.first), string(tt.second)}; !slices.Equal(ran, want) {
				t.Fatalf("the exit ran %v, want %v", ran, want)
			}
		})
	}
}

func TestAPanickingExitStepStopsNoneAfterIt(t *testing.T) {
	whole := strings.Fields(theWholeExit)
	for i, panicking := range whole {
		t.Run(panicking, func(t *testing.T) {
			// Arrange
			var ran []string
			e := recordedExit(slices.Concat(whole[:i], whole[i+1:]), &ran)
			e.arm(exitStep(panicking), func() { panic(panicking + " broke") })

			// Act
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				e.run()
			}()

			// Assert
			if want := slices.Concat(whole[:i], whole[i+1:]); !slices.Equal(ran, want) {
				t.Errorf("the exit ran %v, want every other step", ran)
			}
			if recovered != panicking+" broke" {
				t.Errorf("the exit ended with the panic %v, want the step's own", recovered)
			}
		})
	}
}

func TestArmingAnExitStepWronglyPanics(t *testing.T) {
	tests := []struct {
		name string
		arm  func(e *exitSteps)
		want string
	}{
		{"a step the order does not name", func(e *exitSteps) { e.arm("close_doors", func() {}) },
			`zettel: the exit step "close_doors" has no place in exitOrder`},
		{"a step armed already", func(e *exitSteps) { e.arm(exitStateClose, func() {}); e.arm(exitStateClose, func() {}) },
			`zettel: the exit step "state_close" is armed twice`},
		{"a step with nothing to run", func(e *exitSteps) { e.arm(exitStateClose, nil) },
			`zettel: the exit step "state_close" is armed with nothing to run`},
		{"a step armed by a running exit", func(e *exitSteps) {
			e.arm(exitDrainMerges, func() { e.arm(exitStateClose, func() {}) })
			e.run()
		}, `zettel: the exit step "state_close" is armed after the exit began`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			e := newExitSteps(newTeardownClock(dlog.NewTestLogger()), nil)

			// Act
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				tt.arm(e)
			}()

			// Assert
			if recovered != tt.want {
				t.Fatalf("arming panicked with %v, want %q", recovered, tt.want)
			}
		})
	}
}

func TestArmBuiltLeavesAPartTheGraphLacksUnarmed(t *testing.T) {
	// Arrange
	var ran []string
	e := newExitSteps(newTeardownClock(dlog.NewTestLogger()), nil)

	// Act
	e.armBuilt(exitCloseBanners, nil)
	e.armBuilt(exitSettleRoster, func() { ran = append(ran, "settle_roster") })
	e.run()

	// Assert
	if !slices.Equal(ran, []string{"settle_roster"}) {
		t.Fatalf("the exit ran %v, want the part the graph has alone", ran)
	}
}

// exitingBoot is one run of the spine whose graph has every part the exit
// ends, and what its exit did.
type exitingBoot struct {
	root string
	opts options
	th   *testHooks
	// told are the steps the exit was about to run.
	told []exitStep
	// ran are the graph's own parts, in the order they were ended.
	ran []string
	// serving is the lifetime the graph was built on, once it was.
	serving context.Context
	// leave ends the serving lifetime, as the drain's deadline does.
	leave func()
}

// newExitingBoot arranges a boot that serves until its serve hook leaves, over
// a graph that records each of its parts as the exit ends it.
func newExitingBoot(t *testing.T) *exitingBoot {
	t.Helper()
	bootEnvironment(t)
	stateInMemory(t)
	b := &exitingBoot{root: shortRoot(t)}
	b.opts = options{stateDir: b.root, holder: testHolder(t), pprof: filepath.Join(b.root, "p.sock")}
	b.th = servingHooks(&answeringSequence{})
	b.th.hooks.Exiting = func(steps []exitStep) { b.told = steps }
	b.th.hooks.Graph = func(serving context.Context, p process) (*graph, error) {
		b.serving = serving
		b.leave = func() { p.Exit(standDownOrderly) }
		return b.graph(), nil
	}
	b.th.hooks.Serve = func(context.Context, net.Listener, http.Handler, serveExit) error {
		b.leave()
		return nil
	}
	return b
}

// graph is a graph with every part the exit ends.
func (b *exitingBoot) graph() *graph {
	ended := func(name string) { b.ran = append(b.ran, name) }
	drained := func(name string) func(time.Duration) bool {
		return func(time.Duration) bool { ended(name); return true }
	}
	return &graph{
		StandDownDisabled: noneDisabled,
		DrainLandings:     drained("join_landings"),
		DrainStarts:       drained("join_starts"),
		DrainQueue:        drained("join_queue"),
		DrainMerges:       func(context.Context) { ended("drain_merges") },
		Notices:           newNoticeLifetime(func(ctx context.Context) { <-ctx.Done() }),
		CloseWatchers:     func() { ended("close_watchers") },
		CloseBanners:      func() { ended("close_banners") },
		CloseHeadless:     func() { ended("close_headless") },
		SettleRoster:      func() { ended("settle_roster") },
		CloseRosterWrites: func() { ended("close_roster_writes") },
		ClosePaceWrites:   func() { ended("close_pace_writes") },
		EndSpentSchedule:  func(context.Context) { ended("end_spent_schedule") },
	}
}

// from answers the exit from its step FIRST on.
func from(first string) string {
	return theWholeExit[strings.Index(theWholeExit, first):]
}

// TestABootRunsTheExitStepsItArmed ends the spine at each of its stages: the
// exit runs exactly the steps armed by then, in the one order, and its records
// say so.
func TestABootRunsTheExitStepsItArmed(t *testing.T) {
	refusal := errors.New("this stage is refused")
	tests := []struct {
		name   string
		refuse func(t *testing.T, b *exitingBoot)
		want   string
	}{
		{"the profiling surface is refused", func(_ *testing.T, b *exitingBoot) { b.opts.pprof = "0.0.0.0:6060" },
			from("disarm_goroutine_dump")},
		{"the metrics surface is refused", func(_ *testing.T, b *exitingBoot) {
			b.opts.metricsRoot = filepath.Join(string(filepath.Separator), "nonexistent-live-home", "metrics")
		}, from("pprof_close")},
		{"the runtime profiler cannot be armed", func(t *testing.T, b *exitingBoot) {
			t.Setenv(profiling.ExitProfileEnvironment, filepath.Join(aFile(t, filepath.Join(b.root, "taken")), "profiles"))
		}, from("close_boot_window")},
		{"the boot claim is lost", func(t *testing.T, b *exitingBoot) {
			incumbent, err := daemonaddr.Bind(filepath.Join(b.root, "daemon.addr"), 0)
			if err != nil {
				t.Fatalf("the incumbent could not bind: %v", err)
			}
			t.Cleanup(func() { incumbent.Close() })
		}, from("stop_profiling")},
		{"the life lock cannot be held", func(t *testing.T, b *exitingBoot) {
			aFile(t, filepath.Join(b.root, daemonaddr.LifeDirName))
		}, from("claim_close")},
		{"the socket holders cannot be read", func(_ *testing.T, b *exitingBoot) {
			b.th.hooks.Holders = func(dlog.Logger, string, features.Set) ([]holderensure.Holder, func(context.Context, string) error, error) {
				return nil, nil, refusal
			}
		}, from("life_release")},
		{"the shared listener cannot be taken", func(_ *testing.T, b *exitingBoot) { b.opts.holder = filepath.Join(b.root, "none.sock") },
			from("accept_close")},
		{"the state client cannot be opened", func(t *testing.T, b *exitingBoot) {
			t.Setenv(wsm.EnvTestStateInMemory, "")
			aFile(t, filepath.Join(b.root, "wsm.db"))
		}, from("addr_withdraw")},
		{"the graph cannot be built", func(_ *testing.T, b *exitingBoot) {
			b.th.hooks.Graph = func(context.Context, process) (*graph, error) { return nil, refusal }
		}, from("stop_serving")},
		{"the boot sequence cannot be built", func(_ *testing.T, b *exitingBoot) {
			b.th.hooks.Boot = func(boot.Deps) (boot.Sequence, error) { return nil, refusal }
		}, "drain_merges " + from("stop_merge_notices")},
		{"the reconciliation fails", func(_ *testing.T, b *exitingBoot) {
			b.th.hooks.Boot = func(boot.Deps) (boot.Sequence, error) { return &answeringSequence{err: refusal}, nil }
		}, "drain_merges " + from("stop_merge_notices")},
		{"the surface cannot be built", func(_ *testing.T, b *exitingBoot) {
			b.th.hooks.Server = func(server.Deps) (server.Server, error) { return nil, refusal }
		}, "drain_merges " + from("stop_merge_notices")},
		{"the opening views cannot be published", func(_ *testing.T, b *exitingBoot) {
			inner := b.th.hooks.Graph
			b.th.hooks.Graph = func(ctx context.Context, p process) (*graph, error) {
				built, err := inner(ctx, p)
				built.Prime = func(context.Context) error { return refusal }
				return built, err
			}
		}, "drain_merges " + from("server_close")},
		{"the serve fails", func(_ *testing.T, b *exitingBoot) {
			b.th.hooks.Serve = func(context.Context, net.Listener, http.Handler, serveExit) error {
				b.leave()
				return refusal
			}
		}, theWholeExit},
		{"the daemon leaves in order", nil, theWholeExit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := newExitingBoot(t)
			if tt.refuse != nil {
				tt.refuse(t, b)
			}

			// Act
			err := run(context.Background(), b.opts, b.th.hooks)

			// Assert
			if (err != nil) != (tt.refuse != nil) {
				t.Fatalf("run = %v, want an error only from a refused stage", err)
			}
			want := strings.Fields(tt.want)
			if got := fmt.Sprint(b.told); got != fmt.Sprint(want) {
				t.Errorf("the exit was about to run\n%s\nwant\n%s", got, fmt.Sprint(want))
			}
			requireGraphParts(t, b.ran, want)
			requireExitRecords(t, runLogRecords(t, b.root), want)
			b.requireNothingLeft(t)
		})
	}
}

// TestAPanicInTheBootRunsTheExitStepsItArmed panics the spine while it builds
// its graph: the exit runs what was armed by then, and the panic goes on.
func TestAPanicInTheBootRunsTheExitStepsItArmed(t *testing.T) {
	// Arrange
	b := newExitingBoot(t)
	b.th.hooks.Graph = func(serving context.Context, _ process) (*graph, error) {
		b.serving = serving
		panic("the graph broke")
	}

	// Act
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = run(context.Background(), b.opts, b.th.hooks)
	}()

	// Assert
	if recovered != "the graph broke" {
		t.Fatalf("run ended with the panic %v, want the graph's own", recovered)
	}
	want := strings.Fields(from("stop_serving"))
	if got := fmt.Sprint(b.told); got != fmt.Sprint(want) {
		t.Errorf("the exit was about to run\n%s\nwant\n%s", got, fmt.Sprint(want))
	}
	requireExitRecords(t, runLogRecords(t, b.root), want)
	b.requireNothingLeft(t)
}

// aFile seeds an ordinary file at PATH, where the boot wants something else,
// and answers PATH.
func aFile(t *testing.T, path string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte("an ordinary file, only these words"), 0o644); err != nil {
		t.Fatalf("seed %s: %v", path, err)
	}
	return path
}

// requireNothingLeft requires that the exit let go of the life lock and ended
// the lifetime the graph was built on.
func (b *exitingBoot) requireNothingLeft(t *testing.T) {
	t.Helper()
	locks, err := filepath.Glob(filepath.Join(b.root, daemonaddr.LifeDirName, "*"))
	if err != nil {
		t.Fatalf("list the life locks: %v", err)
	}
	if len(locks) != 0 {
		t.Errorf("the exit left the life locks %v standing", locks)
	}
	if b.serving != nil && b.serving.Err() == nil {
		t.Error("the exit left the serving lifetime standing")
	}
}

// requireGraphParts requires that the exit ended the graph's own recorded
// parts among WANT, in WANT's order.
func requireGraphParts(t *testing.T, ran, want []string) {
	t.Helper()
	parts := []string{"drain_merges", "join_landings", "join_starts", "join_queue", "close_watchers", "close_banners", "close_headless", "settle_roster", "close_roster_writes", "close_pace_writes", "end_spent_schedule"}
	owed := slices.DeleteFunc(slices.Clone(want), func(step string) bool { return !slices.Contains(parts, step) })
	if !slices.Equal(ran, owed) {
		t.Errorf("the graph's parts were ended %v, want %v", ran, owed)
	}
}

// requireExitRecords requires the teardown's record to name the timed steps of
// WANT in their order, and the process's end to be the record after it.
func requireExitRecords(t *testing.T, records []dlog.Record, want []string) {
	t.Helper()
	at := slices.IndexFunc(records, func(r dlog.Record) bool { return r.Operation == "daemon.cmd.teardown" })
	if at < 0 || at+1 >= len(records) || records[at+1].Operation != "daemon.cmd.exit" {
		t.Fatalf("the run log does not end its boot with the teardown's record and then the process's end")
	}
	timed := strings.Fields(theTimedExit)
	var reported []string
	line, _ := records[at].Context["steps"].(string)
	for _, step := range strings.Fields(line) {
		name, _, _ := strings.Cut(step, "=")
		if name != "serve_stop" && name != "stand_down_shims" {
			reported = append(reported, name)
		}
	}
	owed := slices.DeleteFunc(slices.Clone(want), func(step string) bool { return !slices.Contains(timed, step) })
	if !slices.Equal(reported, owed) {
		t.Errorf("the teardown reports %v, want %v", reported, owed)
	}
}
