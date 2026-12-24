//go:build integration

package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"zettel/daemon/integration/harness"

	"zettel/testrun/testenv"
)

// WHAT A TEST RUN MEASURES OF A TEST'S DAEMON IS WIRED WHERE THE HARNESS STARTS
// ONE. Under a profiling run (harness/profile.go) the daemon profiles its whole
// life into the test's own directory and writes the profile when it stops, and
// every workspace the test registers is named as the test's, so a shared
// daemon's labeled profile splits by test. Under a run that counts log records
// (testenv.LogRecordsOut) the test's sweep counts its daemon's.
//
// Not parallel: both are the process's environment, which t.Setenv sets for
// this test alone.
func TestATestsDaemonIsProfiledAndCountedUnderItsTest(t *testing.T) {
	// Arrange
	root := t.TempDir()
	t.Setenv(testenv.ProfileDir, root)
	counted := filepath.Join(t.TempDir(), "records.jsonl")
	t.Setenv(testenv.LogRecordsOut, counted)

	// Act: the inner test's cleanups, the sweep among them, run as it ends.
	var inner, workspace, profile string
	var stopped harness.LogRecord
	t.Run("a daemon serving one workspace", func(t *testing.T) {
		inner = t.Name()
		d := harness.StartDaemon(t, harness.Opts{})
		workspace = harness.Register(t, d, harness.NewRepo(t).Dir).GetId()
		d.Stop()
		profile = filepath.Join(root, testenv.ProfileName(inner), fmt.Sprintf("daemon-%d.cpu.pprof", d.PID()))
		stopped = d.AwaitRunLogOperation("daemon.profiling.exit_stopped")
	})

	// Assert
	if info, err := os.Stat(profile); err != nil || info.Size() == 0 {
		t.Errorf("the daemon's whole-life profile %s: %v, want a written profile", profile, err)
	}
	mapping, err := os.ReadFile(filepath.Join(filepath.Dir(profile), harness.ProfiledWorkspacesFile))
	if err != nil {
		t.Fatal(err)
	}
	if want := workspace + "\t" + inner + "\n"; string(mapping) != want {
		t.Errorf("%s = %q, want %q", harness.ProfiledWorkspacesFile, mapping, want)
	}
	if files, _ := stopped.Context["files"].([]any); len(files) != 1 || files[0] != profile {
		t.Errorf("daemon.profiling.exit_stopped names %v, want the profile %s", stopped.Context["files"], profile)
	}
	counts, err := testenv.ReadLogRecords(counted)
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 1 || counts[inner] == 0 {
		t.Errorf("counts = %v, want one positive count for %s", counts, inner)
	}
}

// A KILLED DAEMON KEEPS ITS PROFILE (harness/profile.go): Go writes nothing of
// a CPU profile before its stop, so a kill used to leave an empty file.
//
// Not parallel, as above.
func TestAProfilingRunKeepsTheProfileOfADaemonItKills(t *testing.T) {
	// Arrange
	root := t.TempDir()
	t.Setenv(testenv.ProfileDir, root)
	d := harness.StartDaemon(t, harness.Opts{})

	// Act
	d.Kill()

	// Assert
	dir := filepath.Join(root, testenv.ProfileName(t.Name()))
	profile := filepath.Join(dir, fmt.Sprintf("daemon-%d.cpu.pprof", d.PID()))
	if info, err := os.Stat(profile); err != nil || info.Size() == 0 {
		t.Fatalf("the killed daemon's whole-life profile %s: %v, want a written profile", profile, err)
	}
	if left, err := filepath.Glob(filepath.Join(dir, "daemon-*.unfinished")); err != nil || len(left) != 0 {
		t.Fatalf("unfinished profiles left: %v, %v, want none", left, err)
	}
}
