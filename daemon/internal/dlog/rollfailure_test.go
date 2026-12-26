package dlog

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"zettel/logging"
	"zettel/logging/repeats"
	"zettel/logging/rolltest"
)

// atCap replaces the open sink NAME of dir's workspace with one of rolltest.Cap
// standing at it, wired as an opened one is (openOneLocked). Records already
// counted for the sink belong to the one it replaces.
func atCap(t *testing.T, s *surfaces, dir, name string) *sink {
	t.Helper()
	ws, opened, err := s.resolve(dir, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.close(); err != nil {
		t.Fatal(err)
	}
	sk, err := openSinkSized(s.logsDir, ws.dir, ws.id, name, opened.target, true, rolltest.Cap, 2)
	if err != nil {
		t.Fatal(err)
	}
	if opened.fold != nil {
		sk.foldRepeats(s)
	}
	sk.dirHash = ws.dirHash
	s.mu.Lock()
	ws.sinks[name] = sk
	s.mu.Unlock()
	return sk
}

// fill brings sk to its cap.
func fill(t *testing.T, sk *sink) { rolltest.Fill(t, sinkWriter{sk}, sk.size) }

type sinkWriter struct{ sk *sink }

func (w sinkWriter) Write(p []byte) (int, error) {
	if err := w.sk.write(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func rollFailed(log string, capBytes int64) rolltest.Record {
	return rolltest.Record{Operation: "daemon.dlog.roll_failed", Level: LevelError, Log: log, Cap: capBytes}
}

func joined(log string) rolltest.Record {
	return rolltest.Record{Operation: "daemon.dlog.roll_elsewhere", Level: LevelInfo, Log: log, Cap: rolltest.Cap, Joined: true}
}

func TestASinkWhoseRollFailsTakesEveryRecordAndRollsLater(t *testing.T) {
	// Arrange: a sink of cap 160, so a retry distance of 10.
	dir, id := newWorkspace(t)
	sk, err := openSinkSized(t.TempDir(), dir, id, "daemon", "", true, 160, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sk.close() })
	unblock := rolltest.Block(t, sk.target)
	first := strings.Repeat("x", 159) + "\n"

	// Act
	wroteFirst, wroteSecond := sk.write([]byte(first)), sk.write([]byte("second\n"))
	heldBody := readText(t, sk.link)
	unblock()
	wroteThird, wroteFourth := sk.write([]byte("third\n")), sk.write([]byte("fourth\n"))
	reports := sk.takeRolls()

	// Assert
	if err := errors.Join(wroteFirst, wroteSecond, wroteThird, wroteFourth); err != nil {
		t.Fatalf("the sink refused a record: %v", err)
	}
	if heldBody != first+"second\n" {
		t.Errorf("the link reads %q after the failed roll, want both records", heldBody)
	}
	if got := readText(t, sk.target+".1") + readText(t, sk.link); got != first+"second\nthird\nfourth\n" {
		t.Errorf("the family holds %q, want every record in order", got)
	}
	if got := readText(t, sk.link); got == "" || strings.Contains(got, "second") {
		t.Errorf("the link reads %q, want only what followed the roll that worked", got)
	}
	if len(reports) != 1 || reports[0].Step != logging.StepOpen || reports[0].Rolled {
		t.Errorf("reports = %v, want the one failed roll", reports)
	}
}

// lockLinkDir has nothing be created beside sk's link for the rest of the test.
func lockLinkDir(t *testing.T, sk *sink) {
	t.Helper()
	linkDir := filepath.Dir(sk.link)
	if err := os.Chmod(linkDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(linkDir, 0o755) })
}

func TestASinkWhoseLinkCannotBeRefreshedStaysInService(t *testing.T) {
	// Arrange
	dir, id := newWorkspace(t)
	sk, err := openSinkSized(t.TempDir(), dir, id, "daemon", "", true, 8, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sk.close() })
	lockLinkDir(t, sk)

	// Act
	err = errors.Join(sk.write([]byte("old-one\n")), sk.write([]byte("new\n")), sk.write([]byte("two\n")))

	// Assert
	if err != nil {
		t.Fatalf("write = %v", err)
	}
	if link := readText(t, sk.link); link != "new\ntwo\n" {
		t.Errorf("the link reads %q, want the fresh file", link)
	}
	if reports := sk.takeRolls(); len(reports) != 1 || reports[0].Step != "refresh_link" || !reports[0].Rolled {
		t.Errorf("reports = %v, want the refresh alone", reports)
	}
}

func TestAClosedSinkStillAnswersWhatItsFileKeptOfItsRolls(t *testing.T) {
	// Arrange: a failed roll nobody recorded.
	dir, id := newWorkspace(t)
	sk, err := openSinkSized(t.TempDir(), dir, id, "daemon", "", true, 8, 2)
	if err != nil {
		t.Fatal(err)
	}
	rolltest.Block(t, sk.target)
	if err := errors.Join(sk.write([]byte("old-one\n")), sk.write([]byte("new\n"))); err != nil {
		t.Fatal(err)
	}

	// Act
	closed := sk.close()
	reports, again := sk.takeRolls(), sk.takeRolls()

	// Assert
	if closed != nil {
		t.Errorf("close = %v, want a failed roll to be no failure of it", closed)
	}
	if len(reports) != 1 || reports[0].Step != logging.StepOpen || again != nil {
		t.Errorf("reports = %v, then %v; want the failed roll once", reports, again)
	}
}

func TestSinkExpireWhoseRollFailsIsNotPoison(t *testing.T) {
	// Arrange: an expired target and an expired generation.
	dir, id := newWorkspace(t)
	sk, err := openSink(t.TempDir(), dir, id, "daemon", "", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sk.close() })
	for _, path := range []string{sk.target, sk.target + ".1"} {
		if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		age(t, path, stdioNow.Add(-logging.DefaultRetention-time.Hour))
	}
	unblock := rolltest.Block(t, sk.target)

	// Act
	out, err := sk.expire(stdioNow)
	poison, reports := sk.poisoned(), sk.takeRolls()
	unblock()
	again, retried := sk.expire(stdioNow)

	// Assert
	if poison != nil || len(reports) != 1 || reports[0].Step != logging.StepOpen {
		t.Errorf("expire kept poison %v and reports %v, want the failed roll alone", poison, reports)
	}
	// The generation is aged under the replacement the roll could not open.
	if err == nil || out.rolled || len(out.removed) != 0 {
		t.Errorf("expire = %+v, %v; want nothing rolled or removed, and the ageing's failure", out, err)
	}
	if retried != nil || !again.rolled || len(again.removed) != 2 {
		t.Errorf("the next expire = %+v, %v; want it rolled and both generations removed", again, retried)
	}
}

func TestEveryFileOfASinkIsPrivate(t *testing.T) {
	for _, name := range []string{"daemon", logging.WarningsSink("daemon")} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			dir, id := newWorkspace(t)
			sk, err := openSinkSized(t.TempDir(), dir, id, name, "", true, 8, 2)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { sk.close() })

			// Act
			err = errors.Join(sk.write([]byte("old-one\n")), sk.write([]byte("new\n")))

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{sk.target, sk.target + ".1"} {
				if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
					t.Errorf("stat %s = %v, %v; want mode 600", path, info, err)
				}
			}
		})
	}
}

// TestAFailedRollIsRecordedInItsWorkspacesOwnLog has every way a workspace's sink
// is written need a roll that fails.
func TestAFailedRollIsRecordedInItsWorkspacesOwnLog(t *testing.T) {
	tests := []struct {
		name string
		sink string
		// before runs before the sink is brought to its cap.
		before func(sk *sink, log Logger, now time.Time)
		act    func(s *surfaces, log Logger, dir string, advance func(time.Duration)) error
		// written is how many records of operation, op when it is empty, the sink's
		// file holds afterwards.
		written   int
		operation string
	}{
		{name: "a record", sink: "daemon", written: 1, act: func(_ *surfaces, log Logger, _ string, _ func(time.Duration)) error {
			log.Info(op, "said", nil)
			return nil
		}},
		// The warnings file holds the record of its own failed roll.
		{name: "a warning", sink: logging.WarningsSink("daemon"), written: 1, act: func(_ *surfaces, log Logger, _ string, _ func(time.Duration)) error {
			log.Warn(op, "said", nil)
			return nil
		}},
		{name: "a client's record", sink: "webapp", written: 1, act: func(s *surfaces, _ Logger, dir string, _ func(time.Duration)) error {
			return s.ClientLog(dir, clientSaid(RuntimeWebapp, nil))
		}},
		{name: "a count, as its window ends", sink: "daemon", written: 2,
			before: func(_ *sink, log Logger, _ time.Time) { sayTwice(log) },
			act: func(_ *surfaces, _ Logger, _ string, advance func(time.Duration)) error {
				advance(repeats.Window)
				return nil
			}},
		// Every other place in the table is taken with nothing written for it, so
		// the new record's place is the open count's.
		{name: "a count, for want of room in the table", sink: "daemon", written: 2,
			before: func(sk *sink, log Logger, now time.Time) {
				sayTwice(log)
				for i := range repeats.TableSize - 1 {
					sk.fold.Admit(repeats.Identity{Level: LevelInfo, Operation: "other." + strconv.Itoa(i)}, now, nil, nil)
				}
			},
			act: func(_ *surfaces, log Logger, _ string, _ func(time.Duration)) error {
				log.Info("daemon.dlog.new", "said", nil)
				return nil
			}},
		{name: "the news of the terminal mirror", sink: logging.WarningsSink("daemon"), written: 1, operation: "daemon.dlog.terminal_mirror_degraded",
			act: func(_ *surfaces, log Logger, _ string, _ func(time.Duration)) error {
				log.(*logger).reportMirror(mirrorStatus{Dropped: 1})
				return nil
			}},
		{name: "another sink's failure", sink: logging.WarningsSink("daemon"), written: 1, operation: "daemon.dlog.sink_poisoned",
			act: func(s *surfaces, _ Logger, dir string, _ func(time.Duration)) error {
				ws, _, err := s.resolve(dir, "webapp")
				if err == nil {
					s.reportSinkFailure(ws, "webapp", errors.New("no room"))
				}
				return err
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _, clock := foldingSurfaces(t)
			dir := sinkKey(t, t.TempDir())
			log, err := s.Workspace(dir)
			if err != nil {
				t.Fatal(err)
			}
			sk := atCap(t, s, dir, tt.sink)
			if tt.before != nil {
				tt.before(sk, log, clock.Now())
			}
			fill(t, sk)
			rolltest.Block(t, sk.target)

			// Act
			err = tt.act(s, log, dir, clock.Advance)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			operation := tt.operation
			if operation == "" {
				operation = op
			}
			if got := ofOperation(readFileRecords(t, sk.target), operation); len(got) != tt.written {
				t.Errorf("the file the sink was on holds %v, want %d records", got, tt.written)
			}
			rec := rolltest.Require(t, workspaceRecords(t, dir, "daemon"), rollFailed(sk.target, rolltest.Cap))
			if rec["workspace_id"] != mintedTestID(dir) || rec["workspace_dir"] != dir || contextOf(rec)["sink"] != tt.sink+".log" {
				t.Errorf("record %v, want it to name the workspace and the sink", rec)
			}
		})
	}
}

func sayTwice(log Logger) {
	for range 2 {
		log.Info(op, "said", nil)
	}
}

func TestALinkThatCannotBeRefreshedIsRecorded(t *testing.T) {
	// Arrange
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	log, err := s.Workspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	sk := atCap(t, s, dir, "daemon")
	fill(t, sk)
	lockLinkDir(t, sk)

	// Act
	log.Info(op, "said", nil)

	// Assert
	failed := ofOperation(workspaceRecords(t, dir, "daemon"), "daemon.dlog.roll_failed")
	if len(failed) != 1 || contextOf(failed[0])["step"] != "refresh_link" || contextOf(failed[0])["rolled"] != true {
		t.Errorf("roll_failed records = %v, want the refresh alone", failed)
	}
}

func TestARollLeftToAnotherProcessIsNoError(t *testing.T) {
	// Arrange
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	log, err := s.Workspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	sk := atCap(t, s, dir, "daemon")
	fill(t, sk)
	rolltest.Occupy(t, sk.target)

	// Act
	log.Info(op, "said", nil)

	// Assert
	rolltest.Require(t, readFileRecords(t, sk.target),
		rolltest.Record{Operation: "daemon.dlog.roll_elsewhere", Level: LevelInfo, Log: sk.target, Cap: rolltest.Cap})
	if hasOperation(workspaceRecords(t, dir, "daemon"), "daemon.dlog.roll_failed") {
		t.Error("the other process's roll is recorded as a failure")
	}
}

// TestARollOfAWorkspaceJustLetGoOfIsRecordedInTheRunLog has a workspace let go of
// after a sink's roll and before anybody records it.
func TestARollOfAWorkspaceJustLetGoOfIsRecordedInTheRunLog(t *testing.T) {
	stops := []struct {
		name string
		stop func(t *testing.T, path string)
		want rolltest.Record
	}{
		{"a failure", func(t *testing.T, path string) { rolltest.Block(t, path) }, rollFailed("", rolltest.Cap)},
		{"a join", func(t *testing.T, path string) { rolltest.RolledByAnother(t, path) }, joined("")},
	}
	ways := []struct {
		name  string
		letGo func(s *surfaces, dir string) error
	}{
		{"evicted", func(s *surfaces, dir string) error { return s.Evict(dir) }},
		{"discarded", func(s *surfaces, dir string) error {
			_, err := s.DiscardWorkspace(dir, mintedTestID(dir), false)
			return err
		}},
		{"attached again", func(s *surfaces, dir string) error { return errors.Join(s.DetachDir(dir), s.AttachDir(dir)) }},
		{"closed with the surfaces", func(s *surfaces, _ string) error { return s.Close() }},
	}
	for _, stop := range stops {
		for _, way := range ways {
			t.Run(stop.name+", "+way.name, func(t *testing.T) {
				// Arrange
				s, runLog := testSurfaces(t)
				dir := sinkKey(t, t.TempDir())
				sk := atCap(t, s, dir, "webapp")
				fill(t, sk)
				stop.stop(t, sk.target)
				if err := sk.write([]byte("{}\n")); err != nil {
					t.Fatal(err)
				}

				// Act
				err := way.letGo(s, dir)

				// Assert
				if err != nil {
					t.Errorf("letting go = %v, want the roll recorded and no error", err)
				}
				want := stop.want
				want.Log = sk.target
				rec := rolltest.Require(t, readRecords(t, runLog), want)
				if rec["workspace_id"] != mintedTestID(dir) || contextOf(rec)["sink"] != "webapp.log" {
					t.Errorf("record %v, want it to name the workspace and the sink", rec)
				}
				if open := openedWorkspaces(s); open != 0 {
					t.Errorf("%d workspaces are open, want none opened for the record", open)
				}
			})
		}
	}
}

func TestSurfacesCloseRecordsTheRunLogsOwnRoll(t *testing.T) {
	// Arrange: a report of the run log's that nobody has recorded.
	s, runLog := testSurfaces(t)
	s.runLog.file.KeepOwnStep(logging.StepDropOldest, errors.New("no room"))

	// Act
	err := s.Close()

	// Assert
	failed := ofOperation(readRecords(t, runLog), "daemon.dlog.roll_failed")
	if err != nil || len(failed) != 1 || contextOf(failed[0])["step"] != logging.StepDropOldest {
		t.Errorf("Close = %v with roll_failed records %v, want the one and no error", err, failed)
	}
}

// TestEveryFailureOfACloseIsAnswered has the descriptors of two sinks gone.
func TestEveryFailureOfACloseIsAnswered(t *testing.T) {
	tests := []struct {
		name  string
		close func(s *surfaces, dir string) error
	}{
		{"of a workspace", func(s *surfaces, dir string) error { return s.Evict(dir) }},
		{"of the surfaces", func(s *surfaces, _ string) error { return s.Close() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testSurfaces(t)
			dir := sinkKey(t, t.TempDir())
			var targets []string
			for _, name := range []string{"daemon", "webapp"} {
				_, sk, err := s.resolve(dir, name)
				if err != nil {
					t.Fatal(err)
				}
				if err := sk.file.File().Close(); err != nil {
					t.Fatal(err)
				}
				targets = append(targets, sk.target)
			}

			// Act
			err := tt.close(s, dir)

			// Assert
			for _, target := range targets {
				if err == nil || !strings.Contains(err.Error(), target) {
					t.Errorf("err = %v, want the failed close of %s in it", err, target)
				}
			}
		})
	}
}

func TestAFailedCloseOfTheSurfacesIsSaidOnTheTerminal(t *testing.T) {
	// Arrange: the run log's descriptor is gone.
	s, runLog := testSurfaces(t)
	if err := s.runLog.file.File().Close(); err != nil {
		t.Fatal(err)
	}
	var terminal strings.Builder

	// Act: as every program of the daemon's closes its log.
	logging.CloseReporting(&terminal, "zettel", s.Close)

	// Assert
	if got := terminal.String(); !strings.HasPrefix(got, "zettel: closing the log failed: ") || !strings.Contains(got, runLog) {
		t.Errorf("terminal = %q, want the run log's failed close", got)
	}
}

func TestAWorkspaceSinkJoinsTheFileAnotherProcessPutInPlace(t *testing.T) {
	// Arrange
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	log, err := s.Workspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	sk := atCap(t, s, dir, "daemon")
	fill(t, sk)
	rolltest.RolledByAnother(t, sk.target)

	// Act
	log.Info(op, "said", nil)

	// Assert
	records := workspaceRecords(t, dir, "daemon")
	rolltest.Require(t, records, joined(sk.target))
	rolltest.RequireJoined(t, sk.file, 0o600)
	if len(ofOperation(records, op)) != 1 || hasOperation(records, "daemon.dlog.roll_failed") {
		t.Errorf("records = %v, want the record in the joined file and no failure", records)
	}
}

func TestAShimLogThatJoinsIsNotSaidToBeRotated(t *testing.T) {
	// Arrange: a shim log at its cap, and so marked, that another process rolled.
	// The workspace's daemon log is open, so what came of the roll is recorded there
	// and not in the run log (openDaemonLog).
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	if _, err := s.Workspace(dir); err != nil {
		t.Fatal(err)
	}
	sk := atCap(t, s, dir, "shim")
	fill(t, sk)
	marked := sk.rotatePending
	rolltest.RolledByAnother(t, sk.target)

	// Act
	lent, err := s.ShimSink(dir)

	// Assert
	if err != nil || lent.File() != sk.file.File() {
		t.Fatalf("ShimSink = %v, %v; want the joined file lent", lent, err)
	}
	if _, err := sk.file.Write([]byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	rolltest.RequireJoined(t, sk.file, 0o600)
	records := workspaceRecords(t, dir, "daemon")
	rolltest.Require(t, records, joined(sk.target))
	if hasOperation(records, "daemon.dlog.shim_rotated") {
		t.Error("the other process's roll is said to be this one's")
	}
	if !marked || sk.rotatePending {
		t.Errorf("marked %v before and %v after, want the mark gone with the old file", marked, sk.rotatePending)
	}
}

func TestARetentionPassThatJoinsRolledNothing(t *testing.T) {
	// Arrange: an expired workspace log and an expired run log, both rolled by
	// another process.
	s, runLog := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	if _, err := s.Workspace(dir); err != nil {
		t.Fatal(err)
	}
	sk := atCap(t, s, dir, "webapp")
	fill(t, sk)
	now := time.Now()
	for _, path := range []string{sk.target, runLog} {
		age(t, path, now.Add(-logging.DefaultRetention-time.Hour))
		rolltest.RolledByAnother(t, path)
	}

	// Act
	s.retainOnce(now)

	// Assert
	rolltest.Require(t, workspaceRecords(t, dir, "daemon"), joined(sk.target))
	run := readRecords(t, runLog)
	if elsewhere := ofOperation(run, "daemon.dlog.roll_elsewhere"); len(elsewhere) != 1 || contextOf(elsewhere[0])["log"] != runLog {
		t.Errorf("the run log's roll_elsewhere records = %v, want its own alone", elsewhere)
	}
	pass := ofOperation(run, "daemon.dlog.retention_pass")
	if len(pass) != 1 {
		t.Fatalf("retention_pass records = %v, want one", pass)
	}
	for name, want := range map[string]any{"failures": 0.0, "sinks_rolled": 0.0, "run_log_rolled": false} {
		if got := contextOf(pass[0])[name]; got != want {
			t.Errorf("the pass says %s = %v, want %v", name, got, want)
		}
	}
}

func openedWorkspaces(s *surfaces) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.workspaces)
}

func TestAFailedRollOfTheRunLogIsRecordedInItsWarningsFile(t *testing.T) {
	// Arrange: a run log at its cap.
	runLog := filepath.Join(t.TempDir(), "daemon.run.log")
	if err := os.WriteFile(runLog, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(runLog, CapBytes); err != nil {
		t.Fatal(err)
	}
	rolltest.Block(t, runLog)
	s, err := openSurfaces(runLog, LevelDebug, io.Discard)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	s.Global().Info(op, "said", nil)
	closed := s.Close()

	// Assert
	if closed != nil {
		t.Fatalf("Close: %v", closed)
	}
	rolltest.Require(t, readFileRecords(t, logging.WarningsPath(runLog)), rollFailed(runLog, CapBytes))
	if info, err := os.Stat(runLog); err != nil || info.Size() <= CapBytes {
		t.Errorf("stat = %v, %v; want the record in the file the log was on", info, err)
	}
}

func TestRetainOnceRecordsEachFailedRollOnce(t *testing.T) {
	// Arrange: an expired workspace log and an expired run log, whose rolls fail.
	s, runLog := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	if _, err := s.Workspace(dir); err != nil {
		t.Fatal(err)
	}
	sk := atCap(t, s, dir, "webapp")
	fill(t, sk)
	now := time.Now()
	for _, path := range []string{sk.target, runLog} {
		age(t, path, now.Add(-logging.DefaultRetention-time.Hour))
		rolltest.Block(t, path)
	}

	// Act
	s.retainOnce(now)

	// Assert
	workspace, run := workspaceRecords(t, dir, "daemon"), readRecords(t, runLog)
	rolltest.Require(t, workspace, rollFailed(sk.target, rolltest.Cap))
	if failed := ofOperation(run, "daemon.dlog.roll_failed"); len(failed) != 1 || contextOf(failed[0])["log"] != runLog {
		t.Errorf("the run log's roll_failed records = %v, want its own alone", failed)
	}
	for _, records := range [][]map[string]any{workspace, run} {
		if hasOperation(records, "daemon.dlog.retention_failed") || hasOperation(records, "daemon.dlog.sink_poisoned") {
			t.Errorf("records = %v, want each failure said once and no poison", records)
		}
	}
	pass := ofOperation(run, "daemon.dlog.retention_pass")
	if len(pass) != 1 || contextOf(pass[0])["failures"] != 2.0 || contextOf(pass[0])["sinks_rolled"] != 0.0 {
		t.Errorf("retention_pass = %v, want both failures counted and nothing rolled", pass)
	}
}

func TestAShimStartsOnTheHeldFileWhenItsProcessRollFails(t *testing.T) {
	// Arrange: a shim log past its hard ceiling, its forced roll asked for.
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	if _, err := s.ShimSink(dir); err != nil {
		t.Fatal(err)
	}
	_, shim, err := s.resolve(dir, "shim")
	if err != nil {
		t.Fatal(err)
	}
	grow := func(size int64) {
		t.Helper()
		if err := shim.file.File().Truncate(size); err != nil {
			t.Fatal(err)
		}
	}
	grow(HardCapBytes)
	s.scanOnce()
	first := <-s.ShimRollRequests()
	unblock := rolltest.Block(t, shim.target)
	held := shim.file.File()

	// Act
	borrowed, err := s.ShimSink(dir)

	// Assert: the shim has the held file, which takes the daemon's records too.
	if err != nil || borrowed.File() != held {
		t.Fatalf("ShimSink = %v, %v; want the held file lent", borrowed, err)
	}
	failed := ofOperation(workspaceRecords(t, dir, "daemon"), "daemon.dlog.roll_failed")
	if len(failed) != 1 || contextOf(failed[0])["log"] != shim.target || contextOf(failed[0])["size_bytes"] != float64(HardCapBytes) {
		t.Errorf("roll_failed records = %v, want the shim log's at its hard ceiling", failed)
	}
	if err := shim.write([]byte("{}\n")); err != nil {
		t.Errorf("a record after the failed roll: %v", err)
	}
	if !shim.rotatePending {
		t.Error("the target is no longer marked for the next process boundary")
	}

	// The next forced roll waits for the retry distance, says the ceiling it
	// waited for, and then rolls.
	s.scanOnce()
	select {
	case req := <-s.ShimRollRequests():
		t.Errorf("a roll was asked for again at once: %+v", req)
	default:
	}
	moved := HardCapBytes + logging.RollRetryDistance(CapBytes)
	grow(moved)
	s.scanOnce()
	select {
	case req := <-s.ShimRollRequests():
		if first.HardBytes != HardCapBytes || req.HardBytes != moved {
			t.Errorf("the requests state the ceilings %d and %d, want %d and %d", first.HardBytes, req.HardBytes, HardCapBytes, moved)
		}
	default:
		t.Error("no roll was asked for past the retry distance")
	}
	ceilings := ofOperation(workspaceRecords(t, dir, "daemon"), "daemon.dlog.shim_hard_ceiling")
	if len(ceilings) != 2 || contextOf(ceilings[1])["hard_ceiling_bytes"] != float64(moved) {
		t.Errorf("shim_hard_ceiling records = %v, want the second to state %d", ceilings, moved)
	}
	unblock()
	again, err := s.ShimSink(dir)
	if err != nil || again.File() == held {
		t.Errorf("ShimSink = %v, %v; want a fresh file", again, err)
	}
	if shim.rotatePending || shim.hardAt != HardCapBytes {
		t.Errorf("rotatePending %v, hardAt %d; want the sink back to normal", shim.rotatePending, shim.hardAt)
	}
}
