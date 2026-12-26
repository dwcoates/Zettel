package mergelogs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zettel/logging"
)

func TestCreateLogMakesItsDirectoryAndTruncates(t *testing.T) {
	// Arrange: a log path whose directory does not exist yet.
	path := filepath.Join(t.TempDir(), mergeLogsDir, "lease-tests-1.log")

	// Act.
	file, err := CreateLog(path)
	if err != nil {
		t.Fatalf("createLog: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Assert.
	info, err := os.Stat(path)
	if err != nil || info.Size() != 0 {
		t.Fatalf("stat = (%v, %v), want an empty log", info, err)
	}
}

func TestCreateLogRefusesWhenItsDirectoryCannotBeMade(t *testing.T) {
	// Arrange: a regular file where the log directory must be.
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, mergeLogsDir), nil, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	// Act.
	_, err := CreateLog(filepath.Join(root, mergeLogsDir, "lease-tests-1.log"))

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "creating the log directory") {
		t.Fatalf("createLog = %v, want the directory refusal", err)
	}
}

func TestACreatedLogIsHeldUntilClosed(t *testing.T) {
	// Arrange.
	path := filepath.Join(t.TempDir(), mergeLogsDir, "00bfb96b635b498a-tests-1.log")
	file, err := CreateLog(path)
	if err != nil {
		t.Fatalf("createLog: %v", err)
	}
	t.Cleanup(func() { _ = file.Close() })
	old := time.Now().Add(-logging.DefaultRetention - time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	// Act: a retention pass over the directory while the log is open.
	report, err := logging.PruneDirectory(filepath.Dir(path), time.Now(), logging.DefaultRetention, IsLog)

	// Assert.
	if err != nil || len(report.Removed) != 0 || len(report.Held) != 1 {
		t.Fatalf("PruneDirectory = (%+v, %v), want the open log held", report, err)
	}
}

func TestIsLog(t *testing.T) {
	cases := []struct {
		base string
		want bool
	}{
		{"00bfb96b635b498a-tests-1.log", true},
		{"00bfb96b635b498a-tests-12.log", true},
		{"00bfb96b635b498a-pre_deploy-1.log", true},
		{"00bfb96b635b498a-deploy-2.log", true},
		{"00bfb96b635b498a-post_deploy-3.log", true},
		{"release-1760000000000000000.log", true},
		{"queue_drained-1760000000000000000-0.log", true},
		{"queue_drained-1760000000000000000-.log", false},
		{"00bfb96b635b498a-tests-1.log.1", false},
		{"00bfb96b635b498a-linting-1.log", false},
		{"release-.log", false},
		{"notes.txt", false},
		{"00bfb96b635b498a-tests-.log", false},
	}
	for _, tc := range cases {
		t.Run(tc.base, func(t *testing.T) {
			// Act / Assert.
			if got := IsLog(tc.base); got != tc.want {
				t.Fatalf("IsLog(%q) = %v, want %v", tc.base, got, tc.want)
			}
		})
	}
}

func TestWriteLogWritesTheWholeBody(t *testing.T) {
	// Arrange.
	path := filepath.Join(t.TempDir(), mergeLogsDir, "lease-tests-2.log")

	// Act.
	err := WriteLog(path, "nothing ran.\n")

	// Assert.
	got, readErr := os.ReadFile(path)
	if err != nil || readErr != nil || string(got) != "nothing ran.\n" {
		t.Fatalf("writeLog = %v, file = (%q, %v), want the body", err, got, readErr)
	}
}

func TestOpenLogAtKeepsOnlyWhatComesBeforeTheOffset(t *testing.T) {
	tests := []struct {
		name string
		at   int64
		want string
	}{
		{name: "cuts what follows", at: 4, want: "one\nnew\n"},
		{name: "keeps a whole shorter log", at: 100, want: "one\ntwo\nnew\n"},
		{name: "starts afresh at zero", at: 0, want: "new\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "logs", "run.log")
			if err := WriteLog(path, "one\ntwo\n"); err != nil {
				t.Fatalf("seed: %v", err)
			}

			// Act
			file, err := OpenLogAt(path, tt.at)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			_, writeErr := file.WriteString("new\n")
			closeErr := file.Close()

			// Assert
			body, err := os.ReadFile(path)
			if err != nil || writeErr != nil || closeErr != nil || string(body) != tt.want {
				t.Fatalf("log = %q (%v %v %v), want %q", body, err, writeErr, closeErr, tt.want)
			}
		})
	}
}
