package dlog

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zettel/logging"
)

// noRollFails is the report of a log whose every roll is to finish.
func noRollFails(t *testing.T) func(logging.RollFailure) {
	return func(f logging.RollFailure) { t.Errorf("a roll failed: %v", &f) }
}

// blockRolls has every roll of the log at path fail before it renames anything,
// a directory having the name its replacement needs, until the answer is called.
func blockRolls(t *testing.T, path string) (unblock func()) {
	t.Helper()
	if err := os.Mkdir(logging.ReplacementPath(path), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(logging.ReplacementPath(path)); err != nil {
			t.Fatal(err)
		}
	}
}

// small replaces the open sink NAME of dir's workspace with one of cap CAPBYTES
// that reports as an opened one does.
func small(t *testing.T, s *surfaces, dir, name string, capBytes int64) *sink {
	t.Helper()
	ws, opened, err := s.resolve(dir, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.close(); err != nil {
		t.Fatal(err)
	}
	sk, err := openSinkSized(s.logsDir, ws.dir, ws.id, name, opened.target, true, capBytes, 2, func(f logging.RollFailure) {
		s.reportRollFailure(ws, name, f)
	})
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	ws.sinks[name] = sk
	s.mu.Unlock()
	return sk
}

func requireRollFailed(t *testing.T, records []map[string]any, log string) map[string]any {
	t.Helper()
	failed := ofOperation(records, "daemon.dlog.roll_failed")
	if len(failed) != 1 || failed[0]["level"] != LevelError {
		t.Fatalf("roll_failed records = %v, want one error", failed)
	}
	ctx := contextOf(failed[0])
	for _, key := range []string{"size_bytes", "cap_bytes", "cause"} {
		if ctx[key] == nil {
			t.Errorf("context %v, want %s in it", ctx, key)
		}
	}
	if ctx["log"] != log || ctx["step"] != logging.StepOpen || ctx["rolled"] != false {
		t.Errorf("context %v, want the failed open of %s", ctx, log)
	}
	return failed[0]
}

func TestASinkWhoseRollFailsTakesEveryRecordAndRollsLater(t *testing.T) {
	// Arrange: a sink of cap 160, so a retry distance of 10.
	dir, id := newWorkspace(t)
	var failures []logging.RollFailure
	sk, err := openSinkSized(t.TempDir(), dir, id, "daemon", "", true, 160, 2, func(f logging.RollFailure) { failures = append(failures, f) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sk.close() })
	unblock := blockRolls(t, sk.target)
	first := strings.Repeat("x", 159) + "\n"

	// Act
	wroteFirst, wroteSecond := sk.write([]byte(first)), sk.write([]byte("second\n"))
	heldBody := readText(t, sk.link)
	unblock()
	wroteThird, wroteFourth := sk.write([]byte("third\n")), sk.write([]byte("fourth\n"))
	closed := sk.close()

	// Assert
	if err := errors.Join(wroteFirst, wroteSecond, wroteThird, wroteFourth, closed); err != nil {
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
	if len(failures) != 1 || failures[0].Step != logging.StepOpen {
		t.Errorf("reported %v, want the one failed roll", failures)
	}
}

func TestASinkWhoseLinkCannotBeRefreshedStaysInService(t *testing.T) {
	// Arrange: nothing can be created beside the link.
	dir, id := newWorkspace(t)
	var failures []logging.RollFailure
	sk, err := openSinkSized(t.TempDir(), dir, id, "daemon", "", true, 8, 2, func(f logging.RollFailure) { failures = append(failures, f) })
	if err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Dir(sk.link)
	if err := os.Chmod(linkDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(linkDir, 0o755) })

	// Act
	err = errors.Join(sk.write([]byte("old-one\n")), sk.write([]byte("new\n")), sk.write([]byte("two\n")))
	link := readText(t, sk.link)
	closed := sk.close()

	// Assert
	if err != nil || closed != nil {
		t.Fatalf("write = %v, close = %v", err, closed)
	}
	if link != "new\ntwo\n" {
		t.Errorf("the link reads %q, want the fresh file", link)
	}
	if len(failures) != 1 || failures[0].Step != "refresh_link" || !failures[0].Rolled {
		t.Errorf("reported %v, want the refresh alone", failures)
	}
}

func TestSinkExpireWhoseRollFailsIsNotPoison(t *testing.T) {
	// Arrange: an expired target and an expired generation.
	dir, id := newWorkspace(t)
	sk, err := openSink(t.TempDir(), dir, id, "daemon", "", true, noRollFails(t))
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
	unblock := blockRolls(t, sk.target)

	// Act
	out, err := sk.expire(stdioNow)
	poison := sk.poisoned()
	unblock()
	again, retried := sk.expire(stdioNow)

	// Assert
	if _, ok := logging.AsRollFailure(err); !ok || errors.Is(err, ErrPoisoned) || poison != nil {
		t.Errorf("expire = %v with poison %v, want the failed roll alone", err, poison)
	}
	if out.rolled || len(out.removed) != 1 {
		t.Errorf("expire = %+v, want the generation removed and nothing rolled", out)
	}
	if retried != nil || !again.rolled {
		t.Errorf("the next expire = %+v, %v; want it rolled", again, retried)
	}
}

func TestAFailedRollIsRecordedInItsWorkspacesOwnLog(t *testing.T) {
	letGo := map[string]func(s *surfaces, dir string) error{
		"evicted": func(s *surfaces, dir string) error { return s.Evict(dir) },
		// A discard's judgement releases the sinks too, and removes nothing.
		"judged for a discard": func(s *surfaces, dir string) error {
			_, err := s.DiscardWorkspace(dir, mintedTestID(dir), true)
			return err
		},
		"closed with the surfaces": func(s *surfaces, _ string) error { return s.Close() },
	}
	for name, release := range letGo {
		// The daemon's own warnings file holds the record of its own failed roll.
		for _, sinkName := range []string{"webapp", "daemon.warn"} {
			t.Run(sinkName+" "+name, func(t *testing.T) {
				// Arrange
				s, _ := testSurfaces(t)
				dir := sinkKey(t, t.TempDir())
				if _, err := s.Workspace(dir); err != nil {
					t.Fatal(err)
				}
				sk := small(t, s, dir, sinkName, 1<<16)
				blockRolls(t, sk.target)

				// Act: letting go waits for the record.
				err := errors.Join(sk.write([]byte("{\"pad\":\""+strings.Repeat("x", 1<<16)+"\"}\n")), sk.write([]byte("{}\n")))
				released := release(s, dir)

				// Assert
				if err != nil || released != nil {
					t.Fatalf("write = %v, release = %v", err, released)
				}
				rec := requireRollFailed(t, workspaceRecords(t, dir, "daemon"), sk.target)
				if rec["workspace_id"] != mintedTestID(dir) || contextOf(rec)["sink"] != sinkName+".log" {
					t.Errorf("record %v, want it to name the workspace and the sink", rec)
				}
			})
		}
	}
}

func TestAFailedRollOfAWorkspaceWithNoLogIsRecordedInTheRunLog(t *testing.T) {
	// Arrange: a workspace whose directory went before its daemon log opened.
	s, runLog := testSurfaces(t)
	gone := filepath.Join(sinkKey(t, t.TempDir()), "gone")
	ws := &workspaceSinks{dir: gone, id: "0123456789abcdef", dirHash: "01234567", sinks: map[string]*sink{}}

	// Act
	s.reportRollFailure(ws, "webapp", logging.RollFailure{Path: "/l/w.log", Size: 2, Cap: 1, Step: logging.StepOpen, Cause: errors.New("no descriptors")})

	// Assert
	rec := requireRollFailed(t, readRecords(t, runLog), "/l/w.log")
	if rec["workspace_id"] != ws.id {
		t.Errorf("record %v, want it to name the workspace", rec)
	}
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
	blockRolls(t, runLog)
	s, err := openSurfaces(runLog, LevelDebug, &strings.Builder{})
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
	requireRollFailed(t, readFileRecords(t, logging.WarningsPath(runLog)), runLog)
	if info, err := os.Stat(runLog); err != nil || info.Size() <= CapBytes {
		t.Errorf("stat = %v, %v; want the record in the file the log was on", info, err)
	}
}

func TestRetainOnceRecordsAFailedRollOnce(t *testing.T) {
	// Arrange: an expired workspace log whose roll fails.
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	_, sk, err := s.resolve(dir, "webapp")
	if err != nil {
		t.Fatal(err)
	}
	if err := sk.write([]byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	age(t, sk.target, now.Add(-logging.DefaultRetention-time.Hour))
	blockRolls(t, sk.target)

	// Act
	s.retainOnce(now)

	// Assert
	records := workspaceRecords(t, dir, "daemon")
	failed := ofOperation(records, "daemon.dlog.retention_failed")
	if len(failed) != 1 || contextOf(failed[0])["step"] != logging.StepOpen || contextOf(failed[0])["target"] != sk.target {
		t.Errorf("retention_failed records = %v, want the one failed roll", failed)
	}
	if hasOperation(records, "daemon.dlog.roll_failed") || hasOperation(records, "daemon.dlog.sink_poisoned") {
		t.Errorf("records = %v, want the failure said once and no poison", records)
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
		if err := shim.file.File().Truncate(size); err != nil {
			t.Fatal(err)
		}
	}
	grow(HardCapBytes)
	s.scanOnce()
	<-s.ShimRollRequests()
	unblock := blockRolls(t, shim.target)
	held := shim.file.File()

	// Act
	borrowed, err := s.ShimSink(dir)

	// Assert: the shim has the held file, which takes the daemon's records too.
	if err != nil || borrowed.File() != held {
		t.Fatalf("ShimSink = %v, %v; want the held file lent", borrowed, err)
	}
	requireRollFailed(t, workspaceRecords(t, dir, "daemon"), shim.target)
	if err := shim.write([]byte("{}\n")); err != nil {
		t.Errorf("a record after the failed roll: %v", err)
	}
	if !shim.rotatePending {
		t.Error("the target is no longer marked for the next process boundary")
	}

	// The next forced roll waits for the retry distance, and then rolls.
	s.scanOnce()
	select {
	case req := <-s.ShimRollRequests():
		t.Errorf("a roll was asked for again at once: %+v", req)
	default:
	}
	grow(HardCapBytes + logging.RollRetryDistance(CapBytes))
	s.scanOnce()
	select {
	case <-s.ShimRollRequests():
	default:
		t.Error("no roll was asked for past the retry distance")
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

func TestTheStdioLogsReportIsNeverReached(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a write that rolled the stdio log went unnoticed")
		}
	}()
	neverWrittenStdio(logging.RollFailure{Path: "/l/daemon.stdio.log", Step: logging.StepOpen, Cause: errors.New("x")})
}
