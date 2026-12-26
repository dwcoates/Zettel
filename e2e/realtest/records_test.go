package realtest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecordFieldReadsTheContext(t *testing.T) {
	tests := []struct {
		name    string
		context string
		want    string
	}{
		{name: "a string value", context: `{"ws":"alpha"}`, want: "alpha"},
		{name: "a number value", context: `{"ws":-1}`, want: "-1"},
		{name: "no such value", context: `{"other":"x"}`, want: ""},
		{name: "no context", context: ``, want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rec := record{Context: json.RawMessage(test.context)}

			got := rec.field("ws")

			if got != test.want {
				t.Errorf(`field("ws") of %s = %q, want %q`, test.context, got, test.want)
			}
		})
	}
}

func TestReadRecordsKeepsTheRecordsAtOrAfterSince(t *testing.T) {
	since := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "a.log")
	old := `{"timestamp":"2026-01-01T11:59:59Z","template":"old"}` + "\n"
	skipped := `{"timestamp":"2026-01-01T12:00:05Z","template":"before-the-offset"}` + "\n"
	body := old + "not a record\n\n" + `{"timestamp":"2026-01-01T12:00:00Z","template":"new"}` + "\n"
	if err := os.WriteFile(path, []byte(skipped+body), 0o600); err != nil {
		t.Fatalf("write the log: %v", err)
	}

	got, err := readRecords(path, int64(len(skipped)), since)

	if err != nil {
		t.Fatalf("readRecords: %v", err)
	}
	if len(got) != 1 || got[0].Template != "new" {
		t.Errorf("readRecords() = %+v, want the one record at since after the offset", got)
	}
}

func TestReadRecordsOfAMissingFileIsEmpty(t *testing.T) {
	got, err := readRecords(filepath.Join(t.TempDir(), "absent.log"), 0, time.Time{})

	if err != nil || got != nil {
		t.Errorf("readRecords(absent) = %v, %v, want nothing", got, err)
	}
}

func TestRecordsSinceReadsWhatTheSourcesGained(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	line := func(template string) string {
		return `{"timestamp":"2026-01-01T12:00:00Z","template":"` + template + `"}` + "\n"
	}
	if err := os.WriteFile(path, []byte(line("before")), 0o600); err != nil {
		t.Fatalf("write the log: %v", err)
	}
	sources := []Source{{Path: path}}
	snapshot := TakeSnapshot(sources)
	if err := os.WriteFile(path, []byte(line("before")+line("after")), 0o600); err != nil {
		t.Fatalf("append to the log: %v", err)
	}

	got, err := recordsSince(sources, snapshot, time.Time{})

	if err != nil {
		t.Fatalf("recordsSince: %v", err)
	}
	if len(got) != 1 || got[0].Template != "after" {
		t.Errorf("recordsSince() = %+v, want only the record written after the snapshot", got)
	}
}

func TestFirstRecordMatchesTemplateAndCondition(t *testing.T) {
	records := []record{
		{Template: "other", Message: "1"},
		{Template: "wanted", Message: "2"},
		{Template: "wanted", Message: "3"},
	}
	tests := []struct {
		name  string
		match func(record) bool
		want  string
		found bool
	}{
		{name: "the first of the template", match: func(record) bool { return true }, want: "2", found: true},
		{name: "the first the condition takes", match: func(r record) bool { return r.Message == "3" }, want: "3", found: true},
		{name: "none", match: func(record) bool { return false }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, found := firstRecord(records, "wanted", test.match)

			if found != test.found || got.Message != test.want {
				t.Errorf("firstRecord() = %q, %v, want %q, %v", got.Message, found, test.want, test.found)
			}
		})
	}
}
