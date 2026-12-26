package dlog

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"zettel/logging"
	"zettel/logging/rolltest"

	"golang.org/x/sys/unix"
)

func TestIsDaemonLogFamily(t *testing.T) {
	cases := []struct {
		base string
		want bool
	}{
		{"daemon.run.log", true},
		{"daemon.stdio.log", true},
		{"zettel-0054899b8c24410e-daemon-4268611927.log", true},
		{"zettel-0054899b8c24410e-shim-1.log", true},
		{"zettel-0054899b8c24410e-webapp-1.log", true},
		{"zettel-0054899b8c24410e-sidecar-1.log", true},
		{"zettel-9e138edb-daemon-1.log", true},
		{"daemon.run.warn.log", true},
		{"zettel-0054899b8c24410e-daemon-4268611927.warn.log", true},
		{"zettel-0054899b8c24410e-shim-1.warn.log", true},
		{"zettel-0054899b8c24410e-emacs-9A8fUl.warn.log", false},
		{"zettel-0054899b8c24410e-emacs-9A8fUl.log", false},
		{formerLogPrefix + "0054899b8c24410e-daemon-1.log", true},
		{formerLogPrefix + "0054899b8c24410e-shim-1.warn.log", true},
		{formerLogPrefix + "0054899b8c24410e-emacs-9A8fUl.log", false},
		{formerLogPrefix + "notes.log", false},
		{"zettel-0054899b8c24410e-daemon-1.log.1", false},
		{"emacs.central.log", false},
		{"daemon.run.log.1", false},
		{logging.ReplacementPath("daemon.run.log"), false},
		{logging.ReplacementPath("zettel-0054899b8c24410e-daemon-1.log"), false},
		{"merge-diag.txt", false},
	}
	for _, tc := range cases {
		t.Run(tc.base, func(t *testing.T) {
			// Act / Assert.
			if got := isDaemonLogFamily(tc.base); got != tc.want {
				t.Fatalf("isDaemonLogFamily(%q) = %v, want %v", tc.base, got, tc.want)
			}
		})
	}
}

// retentionFixture is real surfaces over a temp logs directory, with the
// files a pass must tell apart.
type retentionFixture struct {
	s       *surfaces
	runLog  string
	logsDir string
	now     time.Time
}

func newRetentionFixture(t *testing.T) retentionFixture {
	t.Helper()
	s, runLog := testSurfaces(t)
	s.BindBeforePrune(func(string) {})
	return retentionFixture{s: s, runLog: runLog, logsDir: filepath.Dir(runLog), now: time.Now()}
}

// file writes name under the logs directory with its last write at at.
func (f retentionFixture) file(t *testing.T, name string, at time.Time) string {
	t.Helper()
	path := filepath.Join(f.logsDir, name)
	if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	age(t, path, at)
	return path
}

func (f retentionFixture) stale() time.Time { return f.now.Add(-logging.DefaultRetention - time.Hour) }

func (f retentionFixture) passRecord(t *testing.T) map[string]any {
	t.Helper()
	var last map[string]any
	for _, rec := range readRecords(t, f.runLog) {
		if rec["operation"] == "daemon.dlog.retention_pass" {
			last = rec
		}
	}
	if last == nil {
		t.Fatalf("no daemon.dlog.retention_pass record in the run log")
	}
	return last
}

func TestRetainOnceRemovesOnlyExpiredDaemonFamiliesNobodyHolds(t *testing.T) {
	cases := []struct {
		name     string
		file     string
		stale    bool
		wantKept bool
	}{
		{name: "an expired orphan workspace target", file: "zettel-0054899b8c24410e-daemon-1.log", stale: true},
		{name: "an expired orphan generation", file: "zettel-0054899b8c24410e-shim-1.log.3", stale: true},
		{name: "an expired run log generation", file: "daemon.run.log.4", stale: true},
		{name: "an expired replacement a cut-off roll left", file: "zettel-0054899b8c24410e-daemon-1.log.next", stale: true},
		{name: "a fresh replacement", file: "zettel-0054899b8c24410e-daemon-1.log.next", wantKept: true},
		{name: "a fresh orphan workspace target", file: "zettel-0054899b8c24410e-webapp-1.log", wantKept: true},
		{name: "an expired Emacs target", file: "zettel-0054899b8c24410e-emacs-9A8fUl.log", stale: true, wantKept: true},
		{name: "an expired target under the former name", file: formerLogPrefix + "0054899b8c24410e-daemon-1.log", stale: true},
		{name: "an expired warnings generation under the former name", file: formerLogPrefix + "0054899b8c24410e-webapp-1.warn.log.2", stale: true},
		{name: "a fresh target under the former name", file: formerLogPrefix + "0054899b8c24410e-shim-1.log", wantKept: true},
		{name: "an expired Emacs target under the former name", file: formerLogPrefix + "0054899b8c24410e-emacs-9A8fUl.log", stale: true, wantKept: true},
		{name: "an expired file of no known shape", file: formerLogPrefix + "notes.log", stale: true, wantKept: true},
		{name: "an expired Emacs central generation", file: "emacs.central.log.2", stale: true, wantKept: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newRetentionFixture(t)
			at := f.now
			if tc.stale {
				at = f.stale()
			}
			path := f.file(t, tc.file, at)

			// Act.
			f.s.retainOnce(f.now)

			// Assert.
			_, err := os.Lstat(path)
			if kept := err == nil; kept != tc.wantKept {
				t.Fatalf("%s kept = %v, want %v", tc.file, kept, tc.wantKept)
			}
		})
	}
}

func TestRetainOnceWithNoTallyBoundPrunesOnlyWhatIsItsOwn(t *testing.T) {
	cases := []struct {
		name string
		// bind makes the process the daemon or one of the services.
		bind func(s *surfaces)
		// wantPruned is whether expired families of the logs directory go.
		wantPruned bool
	}{
		{name: "the daemon, which tallies", bind: func(s *surfaces) { s.BindBeforePrune(func(string) {}) }, wantPruned: true},
		{name: "a service, which binds no tally", bind: func(s *surfaces) { s.BindBeforePrune(nil) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: expired workspace families of both names, an expired log
			// in a registered directory, and a run log and stdio log past the
			// retention.
			f := newRetentionFixture(t)
			tc.bind(f.s)
			families := []string{
				f.file(t, "zettel-0054899b8c24410e-daemon-1.log", f.stale()),
				f.file(t, formerLogPrefix+"0054899b8c24410e-shim-1.warn.log", f.stale()),
			}
			mergeLogs := t.TempDir()
			f.s.RetainDirectory(mergeLogs, func(base string) bool { return filepath.Ext(base) == ".log" })
			mergeLog := createIn(t, mergeLogs, "lease-tests-1.log").Name()
			age(t, mergeLog, f.stale())
			f.s.Global().Info("test.seed", "seed", nil)
			age(t, f.runLog, f.stale())
			std := newStdioFixtureIn(t, f.logsDir)
			f.s.stdio = std.adopt(t)
			// Another daemon holds the same file.
			holdShared(t, std.std)
			std.writeThroughFd(t, "old\n")
			age(t, std.path, f.stale())

			// Act.
			f.s.retainOnce(f.now)

			// Assert.
			for _, path := range families {
				if present(t, path) == tc.wantPruned {
					t.Errorf("%s pruned = %v, want %v", filepath.Base(path), !tc.wantPruned, tc.wantPruned)
				}
			}
			if present(t, mergeLog) {
				t.Errorf("the registered directory's expired log survived")
			}
			ctx := f.passRecord(t)["context"].(map[string]any)
			if ctx["tallied"] != tc.wantPruned || ctx["run_log_rolled"] != true || ctx["stdio_rolled"] != true || ctx["stdio_held"] != float64(1) {
				t.Errorf("pass context %v, want tallied=%v, its own run log and stdio log rolled, and the other daemon's hold counted", ctx, tc.wantPruned)
			}
		})
	}
}

func TestRetainOnceKeepsAnExpiredFormerNameFileAWriterHolds(t *testing.T) {
	// Arrange: a shim that inherited the descriptor holds its shared lock.
	f := newRetentionFixture(t)
	path := f.file(t, formerLogPrefix+"0054899b8c24410e-shim-1.log", f.stale())
	holder, err := os.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	holdShared(t, holder)

	// Act.
	f.s.retainOnce(f.now)

	// Assert.
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("the held file is gone: %v", err)
	}
}

func TestRetainOnceLeavesABusyStdioLogToTheOtherDaemon(t *testing.T) {
	// Arrange: another daemon holds the maintenance lock.
	f := newRetentionFixture(t)
	std := newStdioFixtureIn(t, f.logsDir)
	f.s.stdio = std.adopt(t)
	lockDirectory(t, f.logsDir)

	// Act.
	f.s.retainOnce(f.now)

	// Assert: recorded, and no failure of the pass.
	if !hasOperation(readRecords(t, f.runLog), "daemon.dlog.stdio_busy") {
		t.Errorf("no daemon.dlog.stdio_busy record")
	}
	if ctx := f.passRecord(t)["context"].(map[string]any); ctx["failures"] != float64(0) {
		t.Errorf("pass context %v, want no failures", ctx)
	}
}

func TestRetainOnceRecordsWhatWentWrongWithARollOfTheStdioLog(t *testing.T) {
	cases := []struct {
		name         string
		arrange      func(t *testing.T, f retentionFixture, std stdioFixture)
		wantStep     string
		wantRejoined bool
	}{
		{name: "a log past the retention that cannot roll", arrange: func(t *testing.T, f retentionFixture, std stdioFixture) {
			std.writeThroughFd(t, "old\n")
			age(t, std.path, f.stale())
			rolltest.Block(t, std.path)
		}, wantStep: logging.StepOpen},
		{name: "a log somebody removed", arrange: func(t *testing.T, _ retentionFixture, std stdioFixture) {
			if err := os.Remove(std.path); err != nil {
				t.Fatalf("remove: %v", err)
			}
		}, wantStep: logging.StepRecreate, wantRejoined: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newRetentionFixture(t)
			std := newStdioFixtureIn(t, f.logsDir)
			f.s.stdio = std.adopt(t)
			tc.arrange(t, f, std)

			// Act.
			f.s.retainOnce(f.now)

			// Assert: one record of it, one failure counted, and no roll claimed.
			var rolls []map[string]any
			for _, rec := range readRecords(t, f.runLog) {
				switch rec["operation"] {
				case "daemon.dlog.roll_failed":
					rolls = append(rolls, rec)
				case "daemon.dlog.retention_failed":
					t.Errorf("record %v, want the roll recorded once", rec)
				}
			}
			if len(rolls) != 1 || rolls[0]["level"] != "error" {
				t.Fatalf("roll_failed records %v, want one at error", rolls)
			}
			if ctx := rolls[0]["context"].(map[string]any); ctx["log"] != std.path || ctx["step"] != tc.wantStep {
				t.Errorf("roll_failed context %v, want the stdio log at %s", ctx, tc.wantStep)
			}
			ctx := f.passRecord(t)["context"].(map[string]any)
			if ctx["failures"] != float64(1) || ctx["stdio_rolled"] != false || ctx["stdio_rejoined"] != tc.wantRejoined {
				t.Errorf("pass context %v, want one failure, no roll and rejoined=%v", ctx, tc.wantRejoined)
			}
		})
	}
}

func TestRetainOnceRecordsAStdioLogItCannotAge(t *testing.T) {
	// Arrange.
	f := newRetentionFixture(t)
	std := newStdioFixtureIn(t, f.logsDir)
	f.s.stdio = std.adopt(t)
	f.s.stdio.flock = func(int, int) error { return errors.New("flock refused") }

	// Act.
	f.s.retainOnce(f.now)

	// Assert.
	if !hasOperation(readRecords(t, f.runLog), "daemon.dlog.retention_failed") {
		t.Errorf("no daemon.dlog.retention_failed record")
	}
	if ctx := f.passRecord(t)["context"].(map[string]any); ctx["failures"] != float64(1) {
		t.Errorf("pass context %v, want one failure", ctx)
	}
}

func TestRetainOnceAgesTheRunLogItHolds(t *testing.T) {
	// Arrange: the run log's current file is past the retention.
	f := newRetentionFixture(t)
	f.s.Global().Info("test.seed", "seed", nil)
	age(t, f.runLog, f.stale())

	// Act.
	f.s.retainOnce(f.now)

	// Assert: rolled away, and the pass record is the first in the fresh file.
	rec := f.passRecord(t)
	if rec["context"].(map[string]any)["run_log_rolled"] != true {
		t.Fatalf("pass record %v, want run_log_rolled", rec)
	}
	if _, err := os.Lstat(f.runLog + ".1"); !os.IsNotExist(err) {
		t.Errorf("the expired run log survived as %s.1", f.runLog)
	}
}

func TestRetainOnceLeavesTheGenerationsToAnotherDaemonsRoll(t *testing.T) {
	// Arrange: an expired generation of the run log, which another daemon is rolling.
	f := newRetentionFixture(t)
	generation := f.file(t, filepath.Base(f.runLog)+".1", f.stale())
	rolltest.Occupy(t, f.runLog)

	// Act.
	f.s.retainOnce(f.now)

	// Assert: it stays, which is recorded and is no failure.
	if !present(t, generation) {
		t.Error("the generation is gone, want it left while the log is rolled")
	}
	var left []map[string]any
	for _, rec := range readRecords(t, f.runLog) {
		if rec["operation"] == "daemon.dlog.roll_elsewhere" {
			left = append(left, rec)
		}
	}
	if len(left) != 1 || left[0]["level"] != LevelInfo {
		t.Fatalf("roll_elsewhere records %v, want one at info", left)
	}
	if ctx := left[0]["context"].(map[string]any); ctx["log"] != f.runLog || ctx["step"] != logging.StepAge {
		t.Errorf("roll_elsewhere context %v, want the run log at %s", ctx, logging.StepAge)
	}
	if ctx := f.passRecord(t)["context"].(map[string]any); ctx["failures"] != float64(0) || ctx["removed"] != float64(0) {
		t.Errorf("pass context %v, want nothing removed and no failure", ctx)
	}
}

func TestRetainOnceAgesTheSinksItHolds(t *testing.T) {
	// Arrange: an open workspace sink whose target is past the retention.
	f := newRetentionFixture(t)
	dir := t.TempDir()
	log, err := f.s.Workspace(dir)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	log.Info("test.seed", "seed", nil)
	_, sk, err := f.s.resolve(dir, "daemon")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	age(t, sk.target, f.stale())

	// Act.
	f.s.retainOnce(f.now)

	// Assert.
	ctx := f.passRecord(t)["context"].(map[string]any)
	if ctx["sinks_rolled"] != float64(1) {
		t.Fatalf("pass context %v, want one sink rolled", ctx)
	}
	if _, err := os.Lstat(sk.target); err != nil {
		t.Errorf("the held sink's current target is gone (%v); a held family is the holder's, and its path must stay", err)
	}
}

func TestRetainOnceRecordsAPruneFailure(t *testing.T) {
	// Arrange: a logs directory the pass cannot read.
	f := newRetentionFixture(t)
	if err := os.Chmod(f.logsDir, 0o300); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.logsDir, 0o755) })

	// Act.
	f.s.retainOnce(f.now)

	// Assert.
	if err := os.Chmod(f.logsDir, 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	var failure map[string]any
	for _, rec := range readRecords(t, f.runLog) {
		if rec["operation"] == "daemon.dlog.retention_failed" {
			failure = rec
		}
	}
	if failure == nil || failure["level"] != "error" {
		t.Fatalf("no error-level daemon.dlog.retention_failed record; run log %v", readRecords(t, f.runLog))
	}
	ctx := failure["context"].(map[string]any)
	if ctx["logs_dir"] != f.logsDir || ctx["cause"] == "" {
		t.Errorf("failure context %v, want the logs directory and the cause", ctx)
	}
	if f.passRecord(t)["context"].(map[string]any)["failures"] != float64(1) {
		t.Errorf("the pass record does not count the failure")
	}
}

func TestSurfacesAdoptStdio(t *testing.T) {
	cases := []struct {
		name          string
		std           func(f stdioFixture) *os.File
		dup           func(int, int) error
		wantErr       bool
		wantAdopted   bool
		wantOperation string
	}{
		{name: "the stdio log is taken over", std: func(f stdioFixture) *os.File { return f.std }, dup: unix.Dup2,
			wantAdopted: true, wantOperation: "daemon.dlog.stdio_adopted"},
		{name: "an unlinked stderr, as the test runner gives a unit, is left alone", std: func(f stdioFixture) *os.File {
			if err := os.Remove(f.path); err != nil {
				panic(err)
			}
			return f.std
		}, dup: func(int, int) error { panic("an fd was touched") }, wantOperation: "daemon.dlog.stdio_not_adopted"},
		{name: "another stderr is left alone", std: func(f stdioFixture) *os.File { return f.target }, dup: unix.Dup2,
			wantOperation: "daemon.dlog.stdio_not_adopted"},
		{name: "a rolled stdio log is taken over", std: func(f stdioFixture) *os.File {
			if err := os.Rename(f.path, f.path+".1"); err != nil {
				panic(err)
			}
			return f.std
		}, dup: unix.Dup2, wantAdopted: true, wantOperation: "daemon.dlog.stdio_adopted"},
		{name: "another file of the logs directory is recorded", std: func(f stdioFixture) *os.File {
			return f.stranger
		}, dup: unix.Dup2, wantOperation: "daemon.dlog.stdio_unrecognized"},
		{name: "a failed takeover is a boot failure", std: func(f stdioFixture) *os.File { return f.std },
			dup: func(int, int) error { return errors.New("dup2 refused") }, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: surfaces whose logs directory holds the stdio log.
			f := newStdioFixture(t)
			f.stranger = createIn(t, f.logsDir, "stranger.log")
			runLog := filepath.Join(f.logsDir, "daemon.run.log")
			s, err := openSurfaces(runLog, LevelDebug, io.Discard)
			if err != nil {
				t.Fatalf("openSurfaces: %v", err)
			}
			t.Cleanup(func() { s.Close() })

			// Act.
			err = s.adoptStdio(tc.std(f), []int{int(f.target.Fd())}, tc.dup)

			// Assert.
			if (err != nil) != tc.wantErr || (s.stdio != nil) != tc.wantAdopted {
				t.Fatalf("adoptStdio = %v, adopted %v; want err=%v adopted=%v", err, s.stdio != nil, tc.wantErr, tc.wantAdopted)
			}
			if tc.wantOperation != "" && !hasOperation(readRecords(t, runLog), tc.wantOperation) {
				t.Errorf("no %s record in the run log", tc.wantOperation)
			}
		})
	}
}

func TestRetainOncePrunesARegisteredDirectory(t *testing.T) {
	// Arrange: a registered directory holding an expired owned file and an
	// expired file it does not own.
	f := newRetentionFixture(t)
	dir := t.TempDir()
	f.s.RetainDirectory(dir, func(base string) bool { return filepath.Ext(base) == ".log" })
	owned := filepath.Join(dir, "lease-tests-1.log")
	other := filepath.Join(dir, "notes.txt")
	for _, path := range []string{owned, other} {
		if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		age(t, path, f.stale())
	}

	// Act.
	f.s.retainOnce(f.now)

	// Assert.
	if _, err := os.Lstat(owned); !os.IsNotExist(err) {
		t.Errorf("the expired owned file survived the pass")
	}
	if _, err := os.Lstat(other); err != nil {
		t.Errorf("the file the predicate does not own was removed: %v", err)
	}
	if ctx := f.passRecord(t)["context"].(map[string]any); ctx["directories"] != float64(2) {
		t.Errorf("pass context %v, want two directories", ctx)
	}
}

func TestRetainOnceAnAbsentRegisteredDirectoryIsNotAFailure(t *testing.T) {
	// Arrange.
	f := newRetentionFixture(t)
	absent := filepath.Join(t.TempDir(), "merge-logs")
	f.s.RetainDirectory(absent, func(string) bool { return true })

	// Act.
	f.s.retainOnce(f.now)

	// Assert.
	if ctx := f.passRecord(t)["context"].(map[string]any); ctx["failures"] != float64(0) {
		t.Fatalf("pass context %v, want no failures", ctx)
	}
	if !hasOperation(readRecords(t, f.runLog), "daemon.dlog.retention_dir_absent") {
		t.Errorf("no daemon.dlog.retention_dir_absent record")
	}
}

func TestRetainDirectoryRefusesTheLogsDirectory(t *testing.T) {
	// Arrange.
	f := newRetentionFixture(t)
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("RetainDirectory accepted the logs directory, whose files would go untallied")
		}
	}()

	// Act.
	f.s.RetainDirectory(f.logsDir+"/", func(string) bool { return true })
}

func TestRetainDirectoryRefusesANilPredicate(t *testing.T) {
	// Arrange.
	f := newRetentionFixture(t)
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("RetainDirectory accepted a nil predicate")
		}
	}()

	// Act.
	f.s.RetainDirectory(t.TempDir(), nil)
}

func TestEveryMintedTargetIsADaemonLogFamily(t *testing.T) {
	for _, name := range SinkNames {
		t.Run(name, func(t *testing.T) {
			// Arrange.
			logsDir := t.TempDir()

			// Act.
			target, err := createTarget(logsDir, "0054899b8c24410e", name)

			// Assert.
			if err != nil {
				t.Fatalf("createTarget: %v", err)
			}
			if !isDaemonLogFamily(filepath.Base(target)) {
				t.Fatalf("minted target %q is not a daemon log family, so the retention pass would never prune it", filepath.Base(target))
			}
		})
	}
}

func TestRetainOnceRunsTheBeforePruneFunctionWhileItsFilesStillExist(t *testing.T) {
	// Arrange.
	f := newRetentionFixture(t)
	path := f.file(t, "zettel-0054899b8c24410e-daemon-1.log", f.stale())
	var reasons []string
	existed := false
	f.s.BindBeforePrune(func(reason string) {
		reasons = append(reasons, reason)
		_, err := os.Lstat(path)
		existed = err == nil
	})

	// Act.
	f.s.retainOnce(f.now)

	// Assert.
	if len(reasons) != 1 || reasons[0] != "retention" || !existed {
		t.Fatalf("before-prune ran with %v, the file existing %v; want once, for retention, before the file went", reasons, existed)
	}
	if _, err := os.Lstat(path); err == nil {
		t.Fatal("the expired file was kept")
	}
}
