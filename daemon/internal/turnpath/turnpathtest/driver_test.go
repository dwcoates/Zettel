package turnpathtest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/turnpath"
)

// warn writes one warning of OPERATION as a step's act.
func warn(d *Driver, operation string) func(context.Context) error {
	return func(context.Context) error {
		d.Log.Warn(operation, "a warning of the test's own", dlog.Context{"why": "the test"})
		return nil
	}
}

func TestAStepIsOverOnceTheWorkItCausedIs(t *testing.T) {
	// Arrange
	d := New(t)
	release, done := make(chan struct{}), false

	// Act
	d.Do("begin work that outlives the act", func(context.Context) error {
		inflight.Default.Go(func() { <-release; done = true })
		close(release)
		return nil
	})

	// Assert
	if !done {
		t.Fatal("the step ended with its work in flight")
	}
}

func TestAStepAnswersItsActsFailure(t *testing.T) {
	// Arrange
	d := New(t)
	refusal := errors.New("refused")

	// Act
	err := d.step(func(context.Context) error { return refusal })

	// Assert
	if !errors.Is(err, refusal) {
		t.Fatalf("the step answered %v, want its act's own failure", err)
	}
}

// TestAStepFailsAtAWarningNoTestExpects proves the fault latch: the step ends
// at the record, while the act that wrote it still runs.
func TestAStepFailsAtAWarningNoTestExpects(t *testing.T) {
	// Arrange
	d := New(t)
	hold := make(chan struct{})
	defer close(hold)

	// Act
	err := d.step(func(ctx context.Context) error {
		if err := warn(d, "daemon.test.unexpected")(ctx); err != nil {
			return err
		}
		<-hold
		return nil
	})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "daemon.test.unexpected") || !strings.Contains(err.Error(), "a warning of the test's own") {
		t.Fatalf("the step answered %v, want the unexpected record named", err)
	}
	// THE DRIVER'S OWN CLEANUP IS A STEP TOO, which the record would fail.
	d.ExpectWarnings("daemon.test.unexpected")
}

func TestAStepLetsAnExpectedWarningStand(t *testing.T) {
	tests := []struct {
		name    string
		declare func(*Driver)
	}{
		{"its operation was named", func(d *Driver) { d.ExpectWarnings("daemon.test.expected") }},
		{"the test judges its own warnings", func(d *Driver) { d.JudgesItsOwnWarnings() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d := New(t)
			tt.declare(d)

			// Act
			d.Do("write the warning", warn(d, "daemon.test.expected"))

			// Assert
			if got := d.Warnings(); len(got) != 1 || got[0].Operation != "daemon.test.expected" {
				t.Fatalf("the warnings are %v, want the one written", got)
			}
		})
	}
}

// TestAStepThatNeverEndsNamesTheWorkItWaitsFor proves the fallback says what
// hung, ending the wait by the driver's own context rather than its bound.
func TestAStepThatNeverEndsNamesTheWorkItWaitsFor(t *testing.T) {
	// Arrange
	d := New(t)
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(d.ctx)
	whole := d.ctx
	d.ctx = ctx

	// Act
	err := d.step(func(context.Context) error {
		inflight.Default.Go(func() { <-release })
		cancel()
		return nil
	})
	d.ctx = whole
	close(release)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "the step never ended") || !strings.Contains(err.Error(), "driver_test.go") {
		t.Fatalf("the step answered %v, want it to name where the work in flight began", err)
	}
}

func TestAdvanceRunsWhatCameDue(t *testing.T) {
	// Arrange
	d := New(t)
	ran := false
	d.Clock.AfterFunc(time.Minute, func() { ran = true })

	// Act, Assert
	d.Advance(59 * time.Second)
	if ran {
		t.Fatal("a callback ran before it was due")
	}
	d.Advance(time.Second)
	if !ran || !d.Clock.Now().Equal(Epoch.Add(time.Minute)) {
		t.Fatalf("the callback ran: %v, at %v; want it run a minute after the epoch", ran, d.Clock.Now())
	}
}

func TestWhatIsOwedAfterIsServedOnceTheStepIsOtherwiseOver(t *testing.T) {
	// Arrange
	d := New(t)
	var order []string
	owe := func(what string) func() error {
		return func() error { order = append(order, what); return nil }
	}

	// Act
	d.Do("owe both", func(context.Context) error {
		d.serves.after("after", owe("after"))
		d.serves.now("first", owe("first"))
		d.serves.now("second", owe("second"))
		return nil
	})

	// Assert
	if want := []string{"first", "second", "after"}; !slices.Equal(order, want) {
		t.Fatalf("served %q, want %q", order, want)
	}
}

func TestAStepFailsAtAServeThatFails(t *testing.T) {
	// Arrange
	refusal := errors.New("the watch is closed")
	for name, owe := range map[string]func(*serves, string, func() error){"at once": (*serves).now, "after": (*serves).after} {
		t.Run(name, func(t *testing.T) {
			d := New(t)

			// Act
			err := d.step(func(context.Context) error {
				owe(d.serves, "the opening page", func() error { return refusal })
				return nil
			})

			// Assert
			if !errors.Is(err, refusal) || !strings.Contains(err.Error(), "the opening page") {
				t.Fatalf("the step answered %v, want what could not be served and why", err)
			}
		})
	}
}

// TestAFailedStepNamesTheRecordBehindIt proves an act's or a serve's failure
// never hides the record that caused it.
func TestAFailedStepNamesTheRecordBehindIt(t *testing.T) {
	// Arrange
	d := New(t)
	refusal := errors.New("the watch is closed")

	// Act
	err := d.step(func(ctx context.Context) error {
		return errors.Join(warn(d, "daemon.test.cause")(ctx), refusal)
	})
	d.ExpectWarnings("daemon.test.cause")

	// Assert
	if !errors.Is(err, refusal) || !strings.Contains(err.Error(), "daemon.test.cause") {
		t.Fatalf("the step answered %v, want the record and the failure that followed", err)
	}
}

// TestAServeThatNeverEndsIsCutByAnUnexpectedRecord proves the latch stands
// while a frame is being served too.
func TestAServeThatNeverEndsIsCutByAnUnexpectedRecord(t *testing.T) {
	// Arrange
	d := New(t)
	hold := make(chan struct{})
	defer close(hold)

	// Act
	err := d.step(func(ctx context.Context) error {
		d.serves.now("a frame nobody takes", func() error {
			if err := warn(d, "daemon.test.unexpected")(ctx); err != nil {
				return err
			}
			<-hold
			return nil
		})
		return nil
	})
	d.ExpectWarnings("daemon.test.unexpected")

	// Assert
	if err == nil || !strings.Contains(err.Error(), "daemon.test.unexpected") {
		t.Fatalf("the step answered %v, want the unexpected record", err)
	}
}

// TestAStepWaitsForAServeOwedAsItFellIdle proves an idle wait begun before a
// serve never ends the step under it: the serve is owed by work that outlived
// the act, and starts only once the wait has found nothing in flight.
func TestAStepWaitsForAServeOwedAsItFellIdle(t *testing.T) {
	// Arrange
	d := New(t)
	over := make(chan struct{})
	defer close(over)
	acted, wokenAgain := make(chan struct{}), 0

	// Act
	d.Do("begin work that owes a frame as it ends", func(context.Context) error {
		inflight.Default.Go(func() {
			<-acted
			for range 100 { // turns of the loop, by the last of which it took the act's end and waits for idle
				d.serves.arrived <- struct{}{}
			}
			// THE LOOP IS WOKEN BUT HELD at the owed serve's lock until the step's
			// own idle wait, begun before this one, can answer.
			d.serves.mu.Lock()
			d.serves.first = append(d.serves.first, serve{what: "the frame", serve: func() error {
				for range 20 { // each one more turn of the loop, which must not end on the stale answer
					select {
					case d.serves.arrived <- struct{}{}:
						wokenAgain++
					case <-over:
						return nil
					}
				}
				return nil
			}})
			select {
			case d.serves.arrived <- struct{}{}:
			default: // the loop has a turn to take already
			}
			// inflight: joined
			go func() {
				defer d.serves.mu.Unlock()
				if err := inflight.Default.AwaitIdleFor(d.ctx, d.workspaceIDs()); err != nil {
					t.Errorf("the held loop never saw the work end: %v", err)
				}
			}()
		})
		close(acted)
		return nil
	})

	// Assert
	if wokenAgain != 20 {
		t.Fatalf("the step ended after %d of the serve's 20 turns, want it to wait for them all", wokenAgain)
	}
}

func TestNewWithBuildsThePathOnTheChangedDependencies(t *testing.T) {
	// Arrange
	told := false

	// Act
	d := NewWith(t, func(deps *turnpath.Deps) {
		build := deps.Observers
		deps.Observers = func(views turnpath.Views) (turnpath.Observers, error) {
			told = true
			return build(views)
		}
	})

	// Assert
	if !told || d.Path == nil {
		t.Fatalf("the changed builder ran: %v, and the path is %v", told, d.Path)
	}
}

func TestAWorkspaceNeverRegisteredHasNoSession(t *testing.T) {
	// Arrange
	d := New(t)

	// Act
	_, shim := d.shimOf("ws-never")
	_, watcher := d.watcher("ws-never")

	// Assert
	if shim || watcher {
		t.Fatalf("a workspace never registered answers a shim (%v) or a watcher (%v)", shim, watcher)
	}
}
