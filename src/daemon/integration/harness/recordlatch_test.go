package harness

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/integration/grantedclock"
	"zettel/logging"
	"zettel/logging/kernelevent"
)

// awaitLatched waits for a record latch's context to end and answers why.
func awaitLatched(t *testing.T, latch context.Context) string {
	t.Helper()
	wait, cancel := grantedclock.WithBound(latch, DefaultTimeout)
	defer cancel()
	<-wait.Done()
	return grantedclock.Explain(wait).Error()
}

func TestTheRecordLatchEndsItsContextWithTheRecord(t *testing.T) {
	sink := func(d *Daemon, id string) string {
		return filepath.Join(d.StateDir, "logs", "zettel-"+id+"-daemon-1.log")
	}
	cases := []struct {
		name string
		// before runs before the latch is taken and act after it.
		before func(t *testing.T, d *Daemon)
		act    func(t *testing.T, d *Daemon)
	}{
		{name: "a run log record", act: func(t *testing.T, d *Daemon) {
			appendRecords(t, d, warnFor("", "daemon.boom"))
		}},
		{name: "a run log record written before the latch was taken", before: func(t *testing.T, d *Daemon) {
			appendRecords(t, d, warnFor("", "daemon.boom"))
		}},
		{name: "a record after one that fails nothing", act: func(t *testing.T, d *Daemon) {
			appendRecords(t, d, warnFor("", "daemon.declared"))
			appendRecords(t, d, warnFor("", "daemon.boom"))
		}},
		{name: "a record of a workspace sink standing", before: func(t *testing.T, d *Daemon) {
			appendRecordsTo(t, sink(d, "a"), warnFor("/w", "daemon.declared"))
		}, act: func(t *testing.T, d *Daemon) {
			appendRecordsTo(t, sink(d, "a"), warnFor("/w", "daemon.boom"))
		}},
		{name: "a record of a workspace sink made since", act: func(t *testing.T, d *Daemon) {
			appendRecordsTo(t, sink(d, "a"), warnFor("/w", "daemon.declared"))
			appendRecordsTo(t, sink(d, "b"), warnFor("/w", "daemon.boom"))
		}},
		{name: "a record of a warnings file rotated in", before: func(t *testing.T, d *Daemon) {
			appendRecords(t, d, warnFor("", "daemon.declared"))
		}, act: func(t *testing.T, d *Daemon) {
			path := logging.WarningsPath(d.RunLogPath())
			if err := os.Rename(path, path+".1"); err != nil {
				t.Fatalf("rotate the warnings file: %v", err)
			}
			appendRecords(t, d, warnFor("", "daemon.boom"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d := newOwnerForViews(t, t)
			d.ExpectWarnings("daemon.declared")
			if tc.before != nil {
				tc.before(t, d)
			}
			latch := d.watchRecords(t, context.Background())

			// Act
			if tc.act != nil {
				tc.act(t, d)
			}

			// Assert
			if why := awaitLatched(t, latch); !strings.Contains(why, "WARN daemon.boom") {
				t.Fatalf("the latch ended with %q, want the WARN daemon.boom record", why)
			}
		})
	}
}

func TestTheRecordLatchEndsAtAFollowedServicesRecord(t *testing.T) {
	const watcherPID = viewPID + 1
	cases := []struct {
		name string
		// writer is the pid the service's record carries.
		writer   int
		declared bool
		want     string
	}{
		{name: "one it did not declare", writer: watcherPID, want: "the Watcher wrote WARN watcher.boom"},
		{name: "one it declared", writer: watcherPID, declared: true, want: "the daemon wrote WARN daemon.boom"},
		{name: "one of a process that is not the service", writer: watcherPID + 1, want: "the daemon wrote WARN daemon.boom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d := newOwnerForViews(t, t)
			if tc.declared {
				d.ExpectWarnings("watcher.boom")
			}
			d.records.followService(t, latchedService{label: "the Watcher", pid: watcherPID, runLog: d.WatcherRunLogPath()})
			record := warnFor("", "watcher.boom")
			record.PID = tc.writer
			appendRecordsTo(t, d.WatcherRunLogPath(), record)
			latch := d.watchRecords(t, context.Background())

			// Act: the daemon's own fault comes last, so a latch that passed the
			// service's record over ends at this one.
			if tc.want == "the daemon wrote WARN daemon.boom" {
				appendRecords(t, d, warnFor("", "daemon.boom"))
			}

			// Assert
			if why := awaitLatched(t, latch); !strings.Contains(why, tc.want) {
				t.Fatalf("the latch ended with %q, want %q", why, tc.want)
			}
		})
	}
}

func TestAServiceStartedAfterTheRecordLatchIsRefused(t *testing.T) {
	// Arrange
	d := newOwnerForViews(t, t)
	d.watchRecords(t, context.Background())
	tb := NewRecordingTB(t, "TestX")

	// Act
	completed := Within(func() {
		d.records.followService(tb, latchedService{label: "the Watcher", pid: viewPID + 1, runLog: d.WatcherRunLogPath()})
	})

	// Assert
	if completed || !strings.Contains(tb.Failures(), "the Watcher was started after the daemon's record latch") {
		t.Fatalf("completed=%v failures=%q, want the late service refused", completed, tb.Failures())
	}
}

// A daemon's latch is taken before the daemon is started, so a record can be
// read while its process is still unknown.
func TestTheRecordLatchJudgesWhatItReadOnceTheProcessIsKnown(t *testing.T) {
	// Arrange: a record read before its process is named.
	d := newOwnerForViews(t, t)
	d.records = &recordLatch{}
	latch := d.watchRecords(t, context.Background())
	d.records.saw([]LogRecord{{Level: "warn", Operation: "daemon.boom", Message: "m", PID: viewPID}})
	if err := latch.Err(); err != nil {
		t.Fatalf("the latch ended before its process was known: %v", err)
	}

	// Act
	d.started(d.cmd)

	// Assert
	if why := context.Cause(latch); why == nil || !strings.Contains(why.Error(), "daemon.boom") {
		t.Fatalf("the latch ended with %v, want daemon.boom", why)
	}
}

func TestTheRecordLatchClosesOnlyForWhoAnswersForTheRecord(t *testing.T) {
	// Arrange
	owner := newOwnerForViews(t, t)
	ownerLatch := owner.watchRecords(t, context.Background())
	viewTB, otherTB := NewRecordingTB(t, "TestMine"), NewRecordingTB(t, "TestTheirs")
	defer viewTB.RunCleanups()
	defer otherTB.RunCleanups()
	other := owner.View(otherTB)
	view := owner.View(viewTB)
	mine := t.TempDir()
	view.Claim(mine)

	// Act
	appendRecords(t, owner, warnFor(mine, "daemon.mine"))

	// Assert: sweepers judge a record in the order they were latched, the view
	// last, so the others have passed it over once the view's has closed.
	<-view.ctx.Done()
	if why := context.Cause(view.ctx); !strings.Contains(why.Error(), "daemon.mine") {
		t.Fatalf("the view's latch ended with %v, want its claimed record", why)
	}
	if ownerLatch.Err() != nil || other.ctx.Err() != nil {
		t.Fatalf("the owner's latch = %v and another view's = %v, want both open", context.Cause(ownerLatch), context.Cause(other.ctx))
	}
}

func TestSweepersOfOneProcessShareOneReading(t *testing.T) {
	// Arrange
	d := newOwnerForViews(t, t)
	ownerTB, viewTB := NewRecordingTB(t, "TestOwner"), NewRecordingTB(t, "TestMine")
	d.watchRecords(ownerTB, context.Background())
	reading := d.records.stopped

	// Act
	latch := d.watchRecords(viewTB, context.Background())
	shared := d.records.stopped
	viewTB.RunCleanups()
	afterView := d.records.stopped

	// Assert
	if shared != reading || afterView != reading {
		t.Fatal("a second sweeper started a reading of its own")
	}
	if cause := context.Cause(latch); cause != context.Canceled {
		t.Fatalf("a released latch ended with %v, want context.Canceled", cause)
	}
	select {
	case <-reading:
		t.Fatal("the reading ended with a sweeper still latched")
	default:
	}
	ownerTB.RunCleanups()
	<-reading
}

func TestTheRecordLatchClosesWhenItCanNoLongerRead(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, d *Daemon)
		want    string
	}{
		{name: "a line that is no record", arrange: func(t *testing.T, d *Daemon) {
			appendLog(t, logging.WarningsPath(d.RunLogPath()), "not a record\n")
		}, want: "harness: read the daemon's logs for faults: "},
		{name: "no state root", arrange: func(t *testing.T, d *Daemon) {
			d.StateDir = filepath.Join(d.StateDir, "missing")
		}, want: "harness: watch the daemon's logs for faults: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d := newOwnerForViews(t, t)
			tc.arrange(t, d)

			// Act
			latch := d.watchRecords(t, context.Background())

			// Assert
			if why := awaitLatched(t, latch); !strings.Contains(why, tc.want) {
				t.Fatalf("the latch ended with %q, want %q", why, tc.want)
			}
		})
	}
}

// The reading's failure closes the latch of a view taken after it too: nothing
// reads for that view.
func TestALatchTakenAfterTheReadingFailedIsClosedWithItsFailure(t *testing.T) {
	// Arrange
	d := newOwnerForViews(t, t)
	appendLog(t, logging.WarningsPath(d.RunLogPath()), "not a record\n")
	awaitLatched(t, d.watchRecords(t, context.Background()))

	// Act
	later := d.watchRecords(t, context.Background())

	// Assert
	if why := context.Cause(later); why == nil || !strings.Contains(why.Error(), "read the daemon's logs for faults") {
		t.Fatalf("the later latch ended with %v, want the reading's failure", why)
	}
}

// A reading whose sweepers have all left can fail as a later sweeper starts
// another, which it says nothing of.
func TestAnEndedReadingsFailureClosesNoLaterLatch(t *testing.T) {
	// Arrange
	d := newOwnerForViews(t, t)
	gone := NewRecordingTB(t, "TestGone")
	d.watchRecords(gone, context.Background())
	ended := d.records.stopped
	gone.RunCleanups()
	latch := d.watchRecords(t, context.Background())

	// Act
	d.records.fail(ended, errors.New("ENOENT"))

	// Assert
	if err := latch.Err(); err != nil {
		t.Fatalf("the latch ended with %v, want it open", context.Cause(latch))
	}
}

// A file made or replaced between the change of the directory and its being
// followed is written before anything watches it, so nothing reports the write.
func TestAWarningWrittenAsItsFileIsFollowedIsRead(t *testing.T) {
	cases := []struct {
		name   string
		before func(t *testing.T, path string)
		during func(t *testing.T, path string)
	}{
		{name: "in a file that was missing", during: func(t *testing.T, path string) {
			appendRecordsTo(t, path, warnFor("", "daemon.boom"))
		}},
		{name: "in a file rotated in", before: func(t *testing.T, path string) {
			appendRecordsTo(t, path, warnFor("", "daemon.earlier"))
		}, during: func(t *testing.T, path string) {
			warnings := logging.WarningsPath(path)
			if err := os.Rename(warnings, warnings+".1"); err != nil {
				t.Fatal(err)
			}
			appendRecordsTo(t, path, warnFor("", "daemon.boom"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a reading that has read the directory once.
			logs := t.TempDir()
			runLog := filepath.Join(logs, "daemon.run.log")
			if tc.before != nil {
				tc.before(t, runLog)
			}
			r := &warningsReading{logs: logs, runLogs: []string{runLog}, cursors: map[string]*logCursor{}, follow: func([]string) error { return nil }}
			change := kernelevent.Change{Paths: []string{logs}, Names: true}
			if _, err := r.next(t, change); err != nil {
				t.Fatal(err)
			}
			r.follow = func([]string) error { tc.during(t, runLog); return nil }

			// Act
			got, err := r.next(t, change)

			// Assert
			if err != nil || !slices.Equal(operations(got), []string{"daemon.boom"}) {
				t.Fatalf("next = %v, %v, want daemon.boom", operations(got), err)
			}
		})
	}
}

func TestWarningsFilesAreTheRunLogsAndEveryDaemonSinks(t *testing.T) {
	// Arrange
	logs := t.TempDir()
	for _, name := range []string{"zettel-a-daemon-1.log", "zettel-a-daemon-1.warn.log", "zettel-b-daemon-2.warn.log", "zettel-a-shim-1.warn.log"} {
		appendLog(t, filepath.Join(logs, name), "")
	}

	// Act
	got, err := warningsFiles(logs, []string{filepath.Join(logs, "daemon.run.log")})

	// Assert
	want := []string{filepath.Join(logs, "daemon.run.warn.log"), filepath.Join(logs, "zettel-a-daemon-1.warn.log"), filepath.Join(logs, "zettel-b-daemon-2.warn.log")}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("warningsFiles = %v, %v, want %v", got, err, want)
	}
}

// Of a sink of a workspace another sweeper claimed, a sweep reads the warnings
// alone: a log that could not even be decoded does not fail it, and a warning
// naming a directory nobody claimed is not lost.
func TestASweepReadsOnlyTheWarningsOfASinkAnotherSweeperClaimed(t *testing.T) {
	// Arrange
	owner := newOwnerForViews(t, t)
	mineTB, theirsTB := NewRecordingTB(t, "TestMine"), NewRecordingTB(t, "TestTheirs")
	defer mineTB.RunCleanups()
	defer theirsTB.RunCleanups()
	mine, theirs := owner.View(mineTB), owner.View(theirsTB)
	mine.claimID("ws-mine")
	theirs.claimID("ws-theirs")
	target := func(id string) string {
		return filepath.Join(owner.StateDir, "logs", "zettel-"+id+"-daemon-1.log")
	}
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	appendRecordsTo(t, target("ws-mine"), LogRecord{Operation: "daemon.mine", WorkspaceID: "ws-mine", Timestamp: stamp})
	appendRecordsTo(t, target("ws-free"), LogRecord{Operation: "daemon.free", WorkspaceID: "ws-free", Timestamp: stamp})
	appendLog(t, target("ws-theirs"), "not a record\n")
	stray := warnFor("/moved", "daemon.stray")
	stray.WorkspaceID = "ws-theirs"
	appendRecordsTo(t, target("ws-theirs"), stray)

	// Act
	viewRecords, ownerRecords := operations(mine.sweptRecords()), operations(owner.sweptRecords())

	// Assert
	if !slices.Equal(viewRecords, []string{"daemon.mine"}) || !slices.Equal(ownerRecords, []string{"daemon.free", "daemon.stray"}) {
		t.Fatalf("the view swept %v and the owner %v, want [daemon.mine] and [daemon.free daemon.stray]", viewRecords, ownerRecords)
	}
}
