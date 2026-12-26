package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/shim-claude-sidecar/internal/discover"
	"zettel/testrun/testenv"
)

// SUBJECT 5 — restart recovery: no gaps and no repeats.
//
// The cursor rides the batch and commits in the SAME store transaction as the
// records read at that position, which is the exactly-once guarantee. A
// restarted sidecar resumes from the store's cursor — REWOUND to the in-progress
// turn's first record per R10 — and the re-emitted records mint IDENTICAL
// write_ids, so the store absorbs them as success.

// TestARestartLeavesNoGapAndNoRepeat stops the sidecar mid-file, grows the file,
// restarts, and asserts the book holds each unit exactly once.
//
// IT IS ALSO THE SUITE'S ONE ORDERLY BOOT AND STOP of a real process, so it
// asserts what only a process proves of those: the start record's roots, the
// build report's directory, the whole-life profile written on SIGTERM, and that
// every record of a healthy life keeps the logging contract. The profile is asked for through this process's own environment, so the test is
// not parallel.
//
// AND IT PROVES THE PROCESS READS ON THE KERNEL'S EVENTS. A session that was
// there before the boot is read first, so the boot's scan is over by the time the
// subject's own transcript is made, and no rescan comes around within the test:
// that transcript is found only because the kernel reported it. A path the
// kernel refuses is looked at once a second instead, which is an ERROR in the
// log, and a healthy life has none.
func TestARestartLeavesNoGapAndNoRepeat(t *testing.T) {
	// Arrange.
	ctx, cancel := testContext(t)
	defer cancel()
	profiles := t.TempDir()
	t.Setenv(testenv.ProfileDir, profiles)
	store := startFakeStore(t)
	tree := newVendorTree(t)
	captured := loadCapturedSession(t)
	opts := defaultSidecarOptions(t, store.Socket, tree)
	opts.RescanEvery = time.Hour
	cut := 9 // stop after the first response's blocks have been written

	const earlier = "71717171-7171-4171-8171-717171717171"
	before := newGrowingFile(t, tree.sessionPath(captured.Slug, earlier))
	before.AppendLine(encodeRecord(t, retargetSession(t, decodeRecord(t, captured.Lines[7]), earlier, "/work/there-before-the-boot")))

	// Act: read the head of the file, stop, grow it, read the rest.
	first := startSidecar(t, opts)
	firstPID := first.cmd.Process.Pid
	store.awaitStoredCursor(ctx, t, before.Path(), before.Offset())
	g := newGrowingFile(t, tree.sessionPath(captured.Slug, captured.Session))
	for _, line := range captured.Lines[:cut] {
		g.AppendLine(line)
	}
	store.awaitStoredCursor(ctx, t, g.Path(), 1)
	first.Stop()
	firstLog := readLog(t, opts.LogPath)

	for _, line := range captured.Lines[cut:] {
		g.AppendLine(line)
	}
	startSidecar(t, opts)
	lines := store.awaitBookUnits(ctx, t, captured.Session,
		capturedThinking1, capturedBashCall1, capturedThinking2, capturedBashCall2)

	// Assert: no unit appears twice, and the four expected units are all there.
	seen := map[string]int{}
	for _, at := range lines {
		if a := activityOf(at); a != nil {
			seen[a.GetActivityId().GetValue()]++
		}
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("unit %q appears %d times in the book after a restart", id, n)
		}
	}
	for _, want := range []string{capturedThinking1, capturedBashCall1, capturedThinking2, capturedBashCall2} {
		if seen[want] == 0 {
			t.Errorf("unit %q is missing after a restart; the book holds %v", want, sortedStrings(keysOf(toSet(seen))))
		}
	}
	assertAHealthyLifesRecords(t, firstLog)
	assertStartRecordNamesTheRootsAsGlobbed(t, firstLog, tree, store.Socket)
	if _, err := os.Stat(filepath.Join(liveLockDir(opts.StateDir), "shim-claude-sidecar.build.json")); err != nil {
		t.Errorf("no build report in the launch's own run directory: %v", err)
	}
	assertWholeLifeProfile(t, firstLog, filepath.Join(profiles, testenv.ProfileName(t.Name()), fmt.Sprintf("sidecar-%d.cpu.pprof", firstPID)))
}

// assertAHealthyLifesRecords fails on a record of the process that lacks a field
// every record owes, carries a key it has nothing to say under, or warns.
func assertAHealthyLifesRecords(t *testing.T, records []logRecord) {
	t.Helper()
	if len(records) == 0 {
		t.Fatal("the process wrote no record")
	}
	for _, r := range records {
		if r.Timestamp == "" || r.Runtime != "sidecar" || r.PID == 0 || r.Operation == "" || r.Message == "" || r.Context == nil ||
			(r.Verbosity != "normal" && r.Verbosity != "verbose") {
			t.Errorf("a record lacks a field every record owes: %+v", r)
		}
		if r.Level != "info" && r.Level != "debug" {
			t.Errorf("a healthy life wrote a record at %q: op=%q message=%q context=%v", r.Level, r.Operation, r.Message, r.Context)
		}
		for key, value := range r.Context {
			if value == "" {
				t.Errorf("record %q carries %q as an empty string; an unowned fact is an absent key", r.Operation, key)
			}
		}
	}
}

// assertStartRecordNamesTheRootsAsGlobbed fails unless the one start record
// names each root by the spelling discovery globs it under, which is what every
// path logged after it begins with. The tree is under t.TempDir(), whose two
// spellings differ on macOS.
func assertStartRecordNamesTheRootsAsGlobbed(t *testing.T, records []logRecord, tree *vendorTree, storeSocket string) {
	t.Helper()
	var starts []logRecord
	for _, r := range records {
		if r.Operation == "start" {
			starts = append(starts, r)
		}
	}
	if len(starts) != 1 {
		t.Fatalf("one boot wrote %d start records, want 1", len(starts))
	}
	for name, root := range map[string]string{"config root": tree.Root, "spool root": tree.SpoolRoot} {
		if resolved := discover.Normalize(root); !strings.Contains(starts[0].Message, resolved) {
			t.Errorf("the start record does not name the %s as discovery globs it, %s: %s", name, resolved, starts[0].Message)
		}
	}
	for key, want := range map[string]string{"component": "sidecar", "store_socket": storeSocket} {
		if got := starts[0].Context[key]; got != want {
			t.Errorf("the start record's %s = %v, want %q", key, got, want)
		}
	}
}

// assertWholeLifeProfile fails unless the stopped sidecar wrote its profile to
// path and its log says so.
func assertWholeLifeProfile(t *testing.T, records []logRecord, path string) {
	t.Helper()
	if info, err := os.Stat(path); err != nil || info.Size() == 0 {
		t.Errorf("the sidecar's whole-life profile %s: %v, want a written profile", path, err)
	}
	if !slices.ContainsFunc(records, func(r logRecord) bool {
		return strings.HasSuffix(r.Operation, "profiling.exit_stopped") && strings.Contains(r.Message, path)
	}) {
		t.Errorf("the sidecar's log has no profiling.exit_stopped record naming %s", path)
	}
}

func toSet(counts map[string]int) map[string]bool {
	out := make(map[string]bool, len(counts))
	for k := range counts {
		out[k] = true
	}
	return out
}
