package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// CRITIQUE 23 — a refused start, on the REAL binary.
//
// A malformed window is a bootstrap refusal rather than a silent default. What
// each flag and variable resolves to is parseOptions' own tests' (main_test.go);
// what only the process shows is how it leaves. startSidecar treats a failed
// start as a test error rather than as the contract, so this subject launches
// the binary itself.
//
// THE REFUSAL HAPPENS BEFORE THE LOG FILE EXISTS. main parses its options ahead
// of run()'s openLogger, so the contract is exactly three things: exit 1, ONE
// bootstrap record on stderr, and NO log file — a process that created its log
// and then refused would look, to an operator reading the log directory, exactly
// like one that started.

// TestAMalformedDurationFlagRefusesToStart asserts the exit status and the
// stderr record of a window the operator spelled wrong.
func TestAMalformedDurationFlagRefusesToStart(t *testing.T) {
	t.Parallel()
	// Arrange.
	ctx, cancel := testContext(t)
	defer cancel()
	tree := newVendorTree(t)
	fake := startFakeStore(t)
	logPath := filepath.Join(t.TempDir(), "never-created.log")
	args := append([]string{"--store-socket", fake.Socket}, sidecarFlags(t, tree, logPath)...)
	args = append(args, "--stale-grace", "30 seconds")

	// Act.
	proc := launchSidecar(t, args)
	exit := proc.AwaitExit(ctx)

	// Assert: exit 1, and ONE bootstrap record naming the flag it refused.
	if exit != 1 {
		t.Errorf("a malformed window exited %d, wanted 1; its stderr was:\n%s", exit, proc.Stderr())
	}
	records := bootstrapRecords(t, proc.Stderr())
	if len(records) != 1 {
		t.Fatalf("stderr carried %d bootstrap records, wanted exactly one:\n%s", len(records), proc.Stderr())
	}
	if got := records[0].Operation; got != "sidecar.bootstrap" {
		t.Errorf("the bootstrap record names operation %q, wanted sidecar.bootstrap", got)
	}
	if got := records[0].Level; got != "error" {
		t.Errorf("the bootstrap record is at level %q, wanted error", got)
	}
	detail, _ := records[0].Context["error"].(string)
	if !strings.Contains(detail, "--stale-grace") {
		t.Errorf("the bootstrap record does not name the flag it refused: %q", detail)
	}
	// And the refusal came before the log file was opened, so none is left.
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Errorf("stat %s = %v, want no log file from a refused start", logPath, err)
	}
}

// bootstrapRecords parses the bootstrap records a refused start wrote to stderr.
// EVERY non-empty stderr line must be one: a bootstrap refusal's whole output is
// its record, and a stray plain-text line is a defect.
func bootstrapRecords(t *testing.T, stderr string) []logRecord {
	t.Helper()
	var out []logRecord
	for i, line := range strings.Split(stderr, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec logRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("stderr line %d of a refused bootstrap is not JSON: %v\n%s", i+1, err, line)
		}
		out = append(out, rec)
	}
	return out
}
