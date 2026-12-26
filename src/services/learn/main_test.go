package main

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	sharedlogging "zettel/logging"
)

// TestMain keeps the package from ever reaching a vendor, and says so.
func TestMain(m *testing.M) {
	if err := os.Setenv("ZETTEL_FORBID_VENDOR_CALLS", "1"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// errorRecord is what a test here reads of one record of learn's warnings
// file, which holds every warning and error it wrote.
type errorRecord struct {
	Level     string         `json:"level"`
	Operation string         `json:"operation"`
	Context   map[string]any `json:"context"`
}

func errorRecords(t *testing.T, logPath string) []errorRecord {
	t.Helper()
	file, err := os.Open(sharedlogging.WarningsPath(logPath))
	if err != nil {
		t.Fatalf("opening the warnings file: %v", err)
	}
	defer file.Close() //nolint:errcheck // only read
	var out []errorRecord
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		var rec errorRecord
		if err := json.Unmarshal(lines.Bytes(), &rec); err != nil {
			t.Fatalf("decoding %q: %v", lines.Text(), err)
		}
		out = append(out, rec)
	}
	if err := lines.Err(); err != nil {
		t.Fatalf("reading the warnings file: %v", err)
	}
	return out
}

func TestRunRefusesASocketALiveInstanceHolds(t *testing.T) {
	// Arrange: the first instance is its listener, which is all a second one
	// can see of it.
	socketDir, err := os.MkdirTemp("/tmp", "zt")
	if err != nil {
		t.Fatalf("mkdtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "z.sock")
	live, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listening as the first instance: %v", err)
	}
	t.Cleanup(func() { _ = live.Close() })
	work := t.TempDir()
	t.Setenv("ZETTEL_HOME", work)
	t.Setenv("ZETTEL_LOCK_DIR", filepath.Join(work, "run"))
	t.Setenv("ZETTEL_LOG_LEVEL", "info")
	logPath := filepath.Join(work, "learn.log")

	// Act.
	err = run(socket, filepath.Join(work, "learn.db"), logPath)

	// Assert: the refusal is recorded where it was found, and the exit it
	// causes is a failure and the last thing learn says.
	if err == nil {
		t.Fatal("run = nil, want the occupied socket refused")
	}
	if got := exitStatus(err); got != 1 {
		t.Errorf("exit status = %d, want 1", got)
	}
	recorded := errorRecords(t, logPath)
	if len(recorded) != 2 {
		t.Fatalf("records = %+v, want the refusal and the failed exit", recorded)
	}
	if refusal := recorded[0]; refusal.Level != "error" || refusal.Context["step"] != "occupied" {
		t.Errorf("first record = %+v, want an error at step occupied", refusal)
	}
	if exit := recorded[1]; exit.Level != "error" || exit.Operation != "learn.exit" || exit.Context["cause"] != err.Error() {
		t.Errorf("last record = %+v, want learn.exit failing with %q", exit, err)
	}
	if _, err := os.Stat(socket); err != nil {
		t.Errorf("the live instance's socket is gone: %v", err)
	}
}

func TestAnOrderlyRunExitsZero(t *testing.T) {
	// Arrange, Act.
	got := exitStatus(nil)

	// Assert.
	if got != 0 {
		t.Fatalf("exit status = %d, want 0", got)
	}
}
