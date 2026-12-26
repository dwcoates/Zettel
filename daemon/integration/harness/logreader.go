package harness

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// A LOG IS READ ONCE, WHOEVER ASKS. Every await re-reads a growing log at each
// change, a shared process's run log is read by every test that uses the
// process, and a workspace's log is read through its canonical link and, by
// the sweeps, through its target. So a file's decoded records are kept by the
// FILE, not by the path or the test that read it: a read asks the kernel for
// the path's file and size, answers what it holds when nothing was appended,
// with nothing opened, and decodes only the complete lines appended since
// otherwise. A log renamed away and made again is another file, read from its
// start, and one shorter than what was read of it was truncated, and is too.
//
// NO DESCRIPTOR IS HELD BETWEEN READS. A shared process has a log per
// workspace, and a reader each that kept its file open would hold hundreds of
// the host's descriptors at once, which every process on it shares.

// fileID names one file for as long as it exists and ever after, whatever path
// reaches it: a filesystem may give a removed file's inode number to a new
// one, but not with the instant the removed one was made.
type fileID struct {
	dev, ino uint64
	made     int64
}

// logReader is one log file's decoded records up to offset, the byte after the
// last newline they ended at.
type logReader struct {
	id fileID

	mu      sync.Mutex
	offset  int64
	records []LogRecord
	// restarts counts the truncations read, so a cursor (logCursor) knows its
	// count is into records the reader no longer holds.
	restarts int

	// tests is how many tests hold the reader; logReaders.mu guards it.
	tests int
}

// logReaders is every log file being read, and which test reads which. A
// reader lives for as long as any test that read it does.
var logReaders = struct {
	mu     sync.Mutex
	byFile map[fileID]*logReader
	byTest map[testing.TB]map[*logReader]bool
}{byFile: map[fileID]*logReader{}, byTest: map[testing.TB]map[*logReader]bool{}}

// holdLogReaders keeps every log t reads from now on until the cleanups
// registered after this call have run. A fixture whose cleanup sweeps the logs
// calls it before it registers that sweep; any other reader is held from its
// first read (logReaderFor).
func holdLogReaders(t testing.TB) {
	logReaders.mu.Lock()
	defer logReaders.mu.Unlock()
	holdLogReadersLocked(t)
}

func holdLogReadersLocked(t testing.TB) map[*logReader]bool {
	held, ok := logReaders.byTest[t]
	if !ok {
		held = map[*logReader]bool{}
		logReaders.byTest[t] = held
		t.Cleanup(func() { releaseLogReaders(t) })
	}
	return held
}

// releaseLogReaders ends t's hold, and with it every reader no other test
// holds.
func releaseLogReaders(t testing.TB) {
	logReaders.mu.Lock()
	defer logReaders.mu.Unlock()
	for r := range logReaders.byTest[t] {
		if r.tests--; r.tests == 0 {
			delete(logReaders.byFile, r.id)
		}
	}
	delete(logReaders.byTest, t)
}

// logReaderFor answers the reader of the file ID, held for t.
func logReaderFor(t testing.TB, id fileID) *logReader {
	logReaders.mu.Lock()
	defer logReaders.mu.Unlock()
	held := holdLogReadersLocked(t)
	r, ok := logReaders.byFile[id]
	if !ok {
		r = &logReader{id: id}
		logReaders.byFile[id] = r
	}
	if !held[r] {
		held[r] = true
		r.tests++
	}
	return r
}

// readFileRecords reads one log file as readLog describes.
func readFileRecords(t testing.TB, path string) ([]LogRecord, error) {
	read, err := readLogFile(t, path)
	return read.records, err
}

// logRead is one read of a log file: its reader, every record it holds and how
// many truncations it had read. The zero logRead is of a path that names none.
type logRead struct {
	reader   *logReader
	records  []LogRecord
	restarts int
}

// readLogFile reads the file PATH names, for t.
func readLogFile(t testing.TB, path string) (logRead, error) {
	for {
		id, size, err := statFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return logRead{}, nil
		}
		if err != nil {
			return logRead{}, err
		}
		r := logReaderFor(t, id)
		records, restarts, same, err := r.readTo(size, path)
		if err != nil {
			return logRead{}, err
		}
		if same {
			return logRead{reader: r, records: records, restarts: restarts}, nil
		}
		// The path was given another file since it was looked up.
	}
}

// readTo decodes the complete lines written since the last read, and answers
// every record held and how many truncations were read. SIZE is the file's as
// PATH was looked up. It answers false, having read nothing, when PATH names
// another file by the time it is opened.
func (l *logReader) readTo(size int64, path string) (records []LogRecord, restarts int, same bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if size == l.offset {
		return slices.Clip(l.records), l.restarts, true, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, fmt.Errorf("read %s: %w", path, err)
	}
	defer f.Close()
	// SIZE may be a look older than another reader's read, so only the open
	// file's own size says whether it was truncated.
	id, size, err := statOpenFile(f)
	if err != nil {
		return nil, 0, false, err
	}
	if id != l.id {
		return nil, 0, false, nil
	}
	if size < l.offset {
		l.offset, l.records = 0, nil
		l.restarts++
	}
	body := make([]byte, size-l.offset)
	if n, err := f.ReadAt(body, l.offset); err == io.EOF {
		body = body[:n]
	} else if err != nil {
		return nil, 0, false, fmt.Errorf("read %s: %w", path, err)
	}
	// Everything after the last newline is a record still being written.
	body = body[:bytes.LastIndexByte(body, '\n')+1]
	appended, err := decodeRecords(body, path)
	if err != nil {
		return nil, 0, false, err
	}
	l.records = append(l.records, appended...)
	l.offset += int64(len(body))
	return slices.Clip(l.records), l.restarts, true, nil
}

// decodeRecords decodes whole lines of PATH, one record each.
func decodeRecords(body []byte, path string) ([]LogRecord, error) {
	var records []LogRecord
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec LogRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, fmt.Errorf("%s holds a non-JSONL line %q: %w", path, line, err)
		}
		rec.Raw = line
		rec.at, rec.atErr = time.Parse(time.RFC3339Nano, rec.Timestamp)
		records = append(records, rec)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan %s: %w", path, err)
	}
	return records, nil
}

// logCursor reads one path's records as they are appended, each once.
type logCursor struct {
	path     string
	reader   *logReader
	restarts int
	read     int
}

// next answers the records appended since the last call: every record of a
// file that was replaced or truncated since.
func (c *logCursor) next(t testing.TB) ([]LogRecord, error) {
	read, err := readLogFile(t, c.path)
	if err != nil {
		return nil, err
	}
	if read.reader != c.reader || read.restarts != c.restarts {
		c.reader, c.restarts, c.read = read.reader, read.restarts, 0
	}
	appended := read.records[c.read:]
	c.read = len(read.records)
	return appended, nil
}
