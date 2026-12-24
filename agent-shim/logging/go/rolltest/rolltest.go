// Package rolltest is what a test of a log's owner stands on to see what the
// owner records of the log's rolls (logging.RollReport): a log at its cap, the two
// ways its next roll does not go as a roll does, and the record that must follow.
package rolltest

import (
	"bytes"
	"io"
	"os"
	"syscall"
	"testing"

	"zettel/logging"
)

// Cap is the cap of a test's log. An owner's record of a failed roll is far
// smaller than the distance to the next attempt (4096 bytes), so each failure is
// recorded once.
const Cap = 1 << 16

// Fill writes one record to log that brings its file from SIZE bytes to Cap.
func Fill(t testing.TB, log io.Writer, size int64) {
	t.Helper()
	const head, tail = `{"fill":"`, "\"}\n"
	line := append([]byte(head), bytes.Repeat([]byte("x"), Cap-int(size)-len(head)-len(tail))...)
	if _, err := log.Write(append(line, tail...)); err != nil {
		t.Fatal(err)
	}
}

// Block has every roll of the log at path fail before it renames anything, a
// directory having the name its replacement needs, until unblock is called.
func Block(t testing.TB, path string) (unblock func()) {
	t.Helper()
	if err := os.Mkdir(logging.ReplacementPath(path), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Remove(logging.ReplacementPath(path)); err != nil {
			t.Fatal(err)
		}
	}
}

// Occupy has every roll of the log at path find another process rolling it, for
// the rest of the test.
func Occupy(t testing.TB, path string) {
	t.Helper()
	other, err := os.OpenFile(logging.ReplacementPath(path), os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
}

// Record is what an owner must have recorded of a roll that stopped as the
// replacement was opened, the log standing at its cap.
type Record struct {
	Operation string
	Level     string
	// Log is the log's path, and Cap its cap.
	Log string
	Cap int64
}

// Require fails the test unless one record of want.Operation is in RECORDS and
// it is WANT with the six values every record of a roll has. It answers that
// record.
func Require(t testing.TB, records []map[string]any, want Record) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, rec := range records {
		if rec["operation"] == want.Operation {
			found = append(found, rec)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d records of %s, want one: %v", len(found), want.Operation, found)
	}
	if found[0]["level"] != want.Level {
		t.Errorf("level = %v, want %s", found[0]["level"], want.Level)
	}
	ctx, _ := found[0]["context"].(map[string]any)
	for name, value := range map[string]any{
		"log": want.Log, "step": logging.StepOpen, "rolled": false, "size_bytes": float64(want.Cap), "cap_bytes": float64(want.Cap),
	} {
		if ctx[name] != value {
			t.Errorf("%s = %v, want %v", name, ctx[name], value)
		}
	}
	if cause, _ := ctx["cause"].(string); cause == "" {
		t.Errorf("context %v, want the cause in it", ctx)
	}
	return found[0]
}
