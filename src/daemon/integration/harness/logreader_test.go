package harness

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// idOf is the file PATH names now.
func idOf(t *testing.T, path string) fileID {
	t.Helper()
	id, _, err := statFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestALogWithNothingAppendedIsNotOpenedHoweverItIsRead(t *testing.T) {
	// Arrange: a log read once through its link, then made unopenable, so any
	// later open of it fails.
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target.log"), filepath.Join(dir, "daemon.log")
	appendLog(t, target, adRecordLine("daemon.boot.run")+"\n")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	ReadLog(t, link)
	if err := os.Chmod(target, 0); err != nil {
		t.Fatal(err)
	}

	// Act
	got := ReadLog(t, target)

	// Assert
	if want := []string{"daemon.boot.run"}; !slices.Equal(operations(got), want) {
		t.Fatalf("ReadLog with nothing appended = %v, want %v", operations(got), want)
	}
}

func TestReadLogOfAnAppendedLogItMayNotOpenFails(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "daemon.warn.log")
	appendLog(t, path, adRecordLine("daemon.boot.run")+"\n")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := readFileRecords(t, path)

	// Assert
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), path) {
		t.Fatalf("readFileRecords = %v, want the refusal, naming %s", err, path)
	}
}

func TestReadToReadsNothingOfAnotherFileAtItsPath(t *testing.T) {
	cases := []struct {
		name string
		then func(t *testing.T, path string)
	}{
		{name: "the log replaced", then: func(t *testing.T, path string) {
			appendLog(t, path+".new", adRecordLine("b")+"\n")
			if err := os.Rename(path+".new", path); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "the log removed", then: func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a log looked up, then changed before it is opened.
			path := filepath.Join(t.TempDir(), "daemon.log")
			appendLog(t, path, adRecordLine("a")+"\n")
			id, size, err := statFile(path)
			if err != nil {
				t.Fatal(err)
			}
			tc.then(t, path)

			// Act
			records, _, same, err := logReaderFor(t, id).readTo(size, path)

			// Assert
			if err != nil || same || records != nil {
				t.Fatalf("readTo = %v, same %v, %v, want nothing read", operations(records), same, err)
			}
		})
	}
}

func TestStatFileTellsAFileFromTheNextAtItsPath(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "daemon.log")
	appendLog(t, path, "a\n")
	first := idOf(t, path)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	appendLog(t, path, "b\n")

	// Act
	grown, size, err := statFile(path)
	open, openSize, openErr := statOpenFile(f)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	_, _, goneErr := statFile(path)
	appendLog(t, path, "c\n")
	next := idOf(t, path)

	// Assert
	if err != nil || openErr != nil || grown != first || open != first || size != 4 || openSize != 4 {
		t.Fatalf("the grown file is %v of %d bytes (%v) and the open one %v of %d (%v), want %v of 4", grown, size, err, open, openSize, openErr, first)
	}
	if !errors.Is(goneErr, os.ErrNotExist) || next == first {
		t.Fatalf("a removed file stats %v and the next is %v, want it missing and another file than %v", goneErr, next, first)
	}
}

func TestALogsReaderLivesUntilTheLastTestThatReadItEnds(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "daemon.log")
	appendLog(t, path, adRecordLine("daemon.boot.run")+"\n")
	id := idOf(t, path)
	first, second := NewRecordingTB(t, "TestFirst"), NewRecordingTB(t, "TestSecond")
	r := logReaderFor(first, id)
	logReaderFor(first, id)

	// Act
	shared := logReaderFor(second, id)
	first.RunCleanups()
	kept := logReaderFor(second, id)
	second.RunCleanups()

	// Assert
	if shared != r || kept != r {
		t.Fatal("a log a test still reads was given another reader")
	}
	logReaders.mu.Lock()
	defer logReaders.mu.Unlock()
	if logReaders.byFile[r.id] != nil || logReaders.byTest[first] != nil || logReaders.byTest[second] != nil {
		t.Fatal("the reader outlived every test that read it")
	}
}

// A fixture's sweep runs in a cleanup registered before the test reads
// anything, so a hold taken first keeps what the test decoded for it.
func TestHoldLogReadersKeepsAReaderForAnEarlierRegisteredCleanup(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "daemon.log")
	appendLog(t, path, adRecordLine("daemon.boot.run")+"\n")
	tb := NewRecordingTB(t, "TestSwept")
	holdLogReaders(tb)
	var swept *logReader
	id := idOf(t, path)
	tb.Cleanup(func() { swept = logReaderFor(tb, id) })
	read := logReaderFor(tb, id)

	// Act
	tb.RunCleanups()

	// Assert
	if swept != read {
		t.Fatal("the sweep read the log anew")
	}
}

func TestReadLogOfALineThatIsNoRecordFailsEachReadAlike(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "daemon.warn.log")
	appendLog(t, path, adRecordLine("daemon.boot.run")+"\nnot a record\n")

	for range 2 {
		// Act
		records, err := readFileRecords(t, path)

		// Assert
		if records != nil || err == nil || !strings.Contains(err.Error(), `non-JSONL line "not a record"`) {
			t.Fatalf("readFileRecords = %v, %v, want the line refused", records, err)
		}
	}
}

// Two tests may look at one log's size and read it in the other order.
func TestReadToWithAnOlderSizeIsNoTruncation(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "daemon.log")
	appendLog(t, path, adRecordLine("daemon.boot.run")+"\n")
	id, older, err := statFile(path)
	if err != nil {
		t.Fatal(err)
	}
	appendLog(t, path, adRecordLine("daemon.boot.ready")+"\n")
	ReadLog(t, path)

	// Act
	records, restarts, same, err := logReaderFor(t, id).readTo(older, path)

	// Assert
	if err != nil || !same || restarts != 0 || len(records) != 2 {
		t.Fatalf("readTo = %v, %d restarts, %v, want both records and no restart", operations(records), restarts, err)
	}
}

func TestLogCursorReadsEachRecordOnce(t *testing.T) {
	line := func(op string) string { return adRecordLine(op) + "\n" }
	cases := []struct {
		name string
		// then runs after the cursor has read a log of one record.
		then func(t *testing.T, path string)
		want []string
	}{
		{name: "nothing appended", then: func(*testing.T, string) {}},
		{name: "a record appended", then: func(t *testing.T, path string) { appendLog(t, path, line("b")) }, want: []string{"b"}},
		{name: "the log replaced", then: func(t *testing.T, path string) {
			appendLog(t, path+".new", line("c")+line("d"))
			if err := os.Rename(path+".new", path); err != nil {
				t.Fatal(err)
			}
		}, want: []string{"c", "d"}},
		{name: "the log truncated and written again", then: func(t *testing.T, path string) {
			if err := os.Truncate(path, 0); err != nil {
				t.Fatal(err)
			}
			ReadLog(t, path)
			appendLog(t, path, line("e"))
		}, want: []string{"e"}},
		{name: "the log removed", then: func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "daemon.warn.log")
			appendLog(t, path, line("a"))
			c := &logCursor{path: path}
			first, err := c.next(t)
			if err != nil || !slices.Equal(operations(first), []string{"a"}) {
				t.Fatalf("first next = %v, %v, want [a]", operations(first), err)
			}
			tc.then(t, path)

			// Act
			got, err := c.next(t)

			// Assert
			if err != nil || !slices.Equal(operations(got), tc.want) {
				t.Fatalf("next = %v, %v, want %v", operations(got), err, tc.want)
			}
		})
	}
}
