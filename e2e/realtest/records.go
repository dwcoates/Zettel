package realtest

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"
)

// field is one value of the record's context, as text; "" when it has none.
func (r record) field(name string) string {
	var fields map[string]any
	if len(r.Context) == 0 || json.Unmarshal(r.Context, &fields) != nil {
		return ""
	}
	value, ok := fields[name]
	if !ok {
		return ""
	}
	return fmt.Sprint(value)
}

// recordsSince is every record the sources gained since snap whose timestamp
// is at or after since. A line that is not a record is skipped here: the run's
// harvest reads the same bytes and reports it.
func recordsSince(sources []Source, snap Snapshot, since time.Time) ([]record, error) {
	var out []record
	for _, src := range sources {
		reads, _, err := resolveReads(src, snap)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", src.Path, err)
		}
		for _, r := range reads {
			found, err := readRecords(r.path, r.offset, since)
			if err != nil {
				return nil, err
			}
			out = append(out, found...)
		}
	}
	return out, nil
}

func readRecords(path string, offset int64, since time.Time) ([]record, error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open the log %s: %w", path, err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return nil, fmt.Errorf("seek %s to offset %d: %w", path, offset, err)
	}

	var out []record
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1<<20), 1<<24)
	for scanner.Scan() {
		text := scanner.Text()
		if strings.TrimSpace(text) == "" {
			continue
		}
		var rec record
		if json.Unmarshal([]byte(text), &rec) != nil {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, rec.Timestamp)
		if err != nil || at.Before(since) {
			continue
		}
		out = append(out, rec)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read the log %s: %w", path, err)
	}
	return out, nil
}

// firstRecord is the first record of records that carries template and that
// match accepts.
func firstRecord(records []record, template string, match func(record) bool) (record, bool) {
	for _, rec := range records {
		if rec.Template == template && match(rec) {
			return rec, true
		}
	}
	return record{}, false
}
