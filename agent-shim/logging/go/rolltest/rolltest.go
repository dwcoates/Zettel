// Package rolltest is what a test of a log's owner stands on to see what the
// owner records of the log's rolls (logging.RollReport): a log at its cap, the
// ways its next roll does not go as a roll does, and the record that must follow.
package rolltest

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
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

// RolledByAnother has another process roll the log at path, and hold the fresh file
// for the rest of the test.
func RolledByAnother(t testing.TB, path string) {
	t.Helper()
	other, err := logging.OpenRotating(path, Cap, logging.DefaultBackups)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if err := other.Roll(); err != nil {
		t.Fatal(err)
	}
}

// RequireJoined fails the test unless log, of cap Cap and with one generation
// before RolledByAnother, was written since to the file that put at its path: it
// holds it, moved no generation itself, rolls at the cap again, and its file has
// MODE.
func RequireJoined(t testing.TB, log *logging.RotatingFile, mode os.FileMode) {
	t.Helper()
	held, err := log.File().Stat()
	if err != nil {
		t.Fatal(err)
	}
	if named, err := os.Stat(log.Path()); err != nil || !os.SameFile(held, named) {
		t.Errorf("the log is not on the file at its path (%v)", err)
	}
	if held.Mode().Perm() != mode {
		t.Errorf("the file's mode is %o, want %o", held.Mode().Perm(), mode)
	}
	if _, err := os.Stat(log.Path() + ".2"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat of a second generation = %v, want none made", err)
	}
	if room := int(Cap - log.Size()); log.RollsBefore(room) || !log.RollsBefore(room+1) {
		t.Errorf("the log does not roll at its cap, %d bytes on", room)
	}
}

// Record is what an owner must have recorded of a roll of a log at its cap: one
// that stopped as the replacement was opened, or, when Joined, one that found the
// fresh file of RolledByAnother.
type Record struct {
	Operation string
	Level     string
	// Log is the log's path, and Cap its cap.
	Log    string
	Cap    int64
	Joined bool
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
	step, size := logging.StepOpen, want.Cap
	if want.Joined {
		step, size = logging.StepJoin, 0
	}
	ctx, _ := found[0]["context"].(map[string]any)
	for name, value := range map[string]any{
		"log": want.Log, "step": step, "rolled": want.Joined, "size_bytes": float64(size), "cap_bytes": float64(want.Cap),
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
