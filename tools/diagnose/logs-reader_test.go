package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestOrderedBefore(t *testing.T) {
	tests := []struct {
		name                           string
		instantA, seqA, instantB, seqB int64
		want                           bool
	}{
		{name: "an earlier instant comes first", instantA: 1, seqA: 9, instantB: 2, seqB: 0, want: true},
		{name: "a later instant comes after", instantA: 2, seqA: 0, instantB: 1, seqB: 9, want: false},
		{name: "one instant orders by the read's order", instantA: 5, seqA: 1, instantB: 5, seqB: 2, want: true},
		{name: "one instant read later comes after", instantA: 5, seqA: 2, instantB: 5, seqB: 1, want: false},
		{name: "a record is not before itself", instantA: 5, seqA: 1, instantB: 5, seqB: 1, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := orderedBefore(tt.instantA, tt.seqA, tt.instantB, tt.seqB)

			// Assert
			if got != tt.want {
				t.Fatalf("orderedBefore(%d, %d, %d, %d) = %v, want %v", tt.instantA, tt.seqA, tt.instantB, tt.seqB, got, tt.want)
			}
		})
	}
}

// TestSpillReplayAndSortRecordsShareOneOrder pins that an ordered read and a
// follow batch put the same records in the same order: both go through
// orderedBefore, so a site sorting its own way fails here.
func TestSpillReplayAndSortRecordsShareOneOrder(t *testing.T) {
	// Arrange
	base := time.Date(2026, 9, 10, 10, 0, 0, 0, time.UTC)
	var records []record
	for index, offset := range []time.Duration{3 * time.Second, time.Second, 2 * time.Second, time.Second, 0} {
		instant := base.Add(offset)
		stamp := instant.Format(time.RFC3339Nano)
		raw := fmt.Sprintf(`{"timestamp":%q,"runtime":"daemon","level":"info","verbosity":"normal","operation":"op","message":"m%d","context":{}}`, stamp, index)
		rec, err := parseRecord([]byte(raw), int64(index))
		if err != nil {
			t.Fatalf("parseRecord: %v", err)
		}
		records = append(records, rec)
	}
	order, err := newSpillOrder(len(records))
	if err != nil {
		t.Fatalf("newSpillOrder: %v", err)
	}
	defer order.close()
	for _, rec := range records {
		if err := order.add(rec); err != nil {
			t.Fatalf("add: %v", err)
		}
	}

	// Act
	var replayed []string
	if err := order.replay(func(rec record) error {
		replayed = append(replayed, rec.Message)
		return nil
	}); err != nil {
		t.Fatalf("replay: %v", err)
	}
	sorted := append([]record(nil), records...)
	sortRecords(sorted)

	// Assert
	var want []string
	for _, rec := range sorted {
		want = append(want, rec.Message)
	}
	if strings.Join(replayed, ",") != strings.Join(want, ",") || strings.Join(want, ",") != "m4,m1,m3,m2,m0" {
		t.Fatalf("replay order %v, sortRecords order %v, want both m4,m1,m3,m2,m0", replayed, want)
	}
}

func TestHarvestAttribution(t *testing.T) {
	tests := []struct {
		name             string
		workspaceID, dir string
		wantID, wantDir  string
		wantComplete     bool
	}{
		{name: "no workspace is central", wantID: "central", wantDir: "-", wantComplete: true},
		{name: "a workspace's ID and directory are kept", workspaceID: "ws", dir: "/d", wantID: "ws", wantDir: "/d", wantComplete: true},
		{name: "an ID with no directory is incomplete", workspaceID: "ws", wantID: "ws", wantComplete: false},
		{name: "a directory with no ID is incomplete", dir: "/d", wantDir: "/d", wantComplete: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			id, dir, complete := harvestAttribution(tt.workspaceID, tt.dir)

			// Assert
			if id != tt.wantID || dir != tt.wantDir || complete != tt.wantComplete {
				t.Fatalf("harvestAttribution(%q, %q) = %q, %q, %v, want %q, %q, %v",
					tt.workspaceID, tt.dir, id, dir, complete, tt.wantID, tt.wantDir, tt.wantComplete)
			}
		})
	}
}

// TestHarvestRefusesIncompleteAttributionOfRecordsAndFindings pins that a
// harvest's records and its findings are attributed by the one rule.
func TestHarvestRefusesIncompleteAttributionOfRecordsAndFindings(t *testing.T) {
	tests := []struct {
		name string
		act  func(r *harvestRenderer) error
		want string
	}{
		{
			name: "a record",
			act:  func(r *harvestRenderer) error { return r.add(record{Operation: "op", WorkspaceID: "ws"}) },
			want: "harvest record op at  has incomplete workspace attribution",
		},
		{
			name: "a finding",
			act: func(r *harvestRenderer) error {
				return r.finish([]sinkFinding{{sink: sink{workspaceDir: "/d"}, message: "sink absent"}})
			},
			want: "harvest finding has incomplete workspace attribution",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var out strings.Builder
			renderer := &harvestRenderer{out: &out, counts: make(map[harvestKey]int)}

			// Act
			err := tt.act(renderer)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
			if out.Len() != 0 {
				t.Fatalf("a refused harvest printed %q", out.String())
			}
		})
	}
}

func stallRecord(t *testing.T, runtime, operation, message, at string, context map[string]any) record {
	t.Helper()
	instant, err := time.Parse(time.RFC3339, at)
	if err != nil {
		t.Fatal(err)
	}
	pid := int64(7)
	return record{Runtime: runtime, Operation: operation, Message: message, Timestamp: at, instant: instant, Context: context, PID: &pid}
}

func culpritRecord(t *testing.T, at, seconds, source, function, endedAt string) record {
	t.Helper()
	return stallRecord(t, "emacs", "zettel.elisp-stall", "elisp.stall.culprit seconds="+seconds, at,
		map[string]any{"seconds": seconds, "source": source, "function": function, "ended_at": endedAt})
}

func sleptRecord(t *testing.T, at, seconds, endedAt string) record {
	t.Helper()
	return stallRecord(t, "emacs", "zettel.elisp-stall", "elisp.stall.slept ended-at="+endedAt, at,
		map[string]any{"slept": seconds, "ended_at": endedAt})
}

func versionRecord(t *testing.T, at, version string) record {
	t.Helper()
	return stallRecord(t, "daemon", "daemon.deployed_version", "the deployed version is resolved", at, map[string]any{"version": version})
}

// tableRows answers a rendered table's rows, each with its columns' padding
// taken down to one space.
func tableRows(rendered string) []string {
	var rows []string
	for _, line := range strings.Split(strings.TrimSpace(rendered), "\n") {
		rows = append(rows, strings.Join(strings.Fields(line), " "))
	}
	return rows
}

func TestStallsAreRankedByCulpritAndCountedByVersion(t *testing.T) {
	const window = "2026-12-20T00:00:00Z"
	tests := []struct {
		name     string
		records  func(t *testing.T) []record
		summary  string
		culprits []string
		versions []string
	}{
		{
			name:    "no stall",
			records: func(*testing.T) []record { return nil },
			summary: "0 stalls held the editor 0.0 s. The host's sleep, 0.0 s in 0 stalls, is taken out.",
		},
		{
			name: "the culprits come by the seconds they held the editor",
			records: func(t *testing.T) []record {
				return []record{
					culpritRecord(t, "2026-12-20T01:00:00Z", "0.500", "native", "", "1"),
					culpritRecord(t, "2026-12-20T02:00:00Z", "1.000", "timer", "tick", "2"),
					culpritRecord(t, "2026-12-20T03:00:00Z", "0.500", "timer", "tick", "3"),
				}
			},
			summary:  "3 stalls held the editor 2.0 s. The host's sleep, 0.0 s in 0 stalls, is taken out.",
			culprits: []string{"1.5 75.0% 2 1.00 timer:tick", "0.5 25.0% 1 0.50 native"},
			versions: []string{"4.0 2.0 3 1.00 timer:tick"},
		},
		{
			name: "the host's sleep is taken out of the stall it was in, whichever record comes first",
			records: func(t *testing.T) []record {
				return []record{
					sleptRecord(t, "2026-12-20T01:00:05Z", "29.500", "1"),
					culpritRecord(t, "2026-12-20T01:00:00Z", "30.000", "blocked", "", "1"),
					culpritRecord(t, "2026-12-20T02:00:00Z", "10.000", "blocked", "", "2"),
					sleptRecord(t, "2026-12-20T02:00:05Z", "9.980", "2"),
					culpritRecord(t, "2026-12-20T03:00:00Z", "0.250", "redisplay", "", "3"),
				}
			},
			summary:  "2 stalls held the editor 0.8 s. The host's sleep, 39.5 s in 2 stalls, is taken out.",
			culprits: []string{"0.5 66.7% 1 0.50 blocked", "0.2 33.3% 1 0.25 redisplay"},
			versions: []string{"4.0 0.8 2 0.50 blocked"},
		},
		{
			name: "a stall recorded with no end is never taken for one that slept",
			records: func(t *testing.T) []record {
				return []record{culpritRecord(t, "2026-12-20T01:00:00Z", "1.000", "unattributed", "", ""), sleptRecord(t, "2026-12-20T01:00:01Z", "1.000", "")}
			},
			summary:  "1 stalls held the editor 1.0 s. The host's sleep, 0.0 s in 0 stalls, is taken out.",
			culprits: []string{"1.0 100.0% 1 1.00 unattributed"},
			versions: []string{"4.0 1.0 1 1.00 unattributed"},
		},
		{
			name: "a stall belongs to the version deployed when it was recorded",
			records: func(t *testing.T) []record {
				return []record{
					versionRecord(t, "2026-12-20T03:00:00Z", "0.2.0"),
					versionRecord(t, "2026-12-20T01:00:00Z", "0.1.0"),
					versionRecord(t, "2026-12-20T01:30:00Z", "0.1.0"),
					culpritRecord(t, "2026-12-20T00:30:00Z", "0.100", "native", "", "1"),
					culpritRecord(t, "2026-12-20T01:00:00Z", "0.200", "native", "", "2"),
					culpritRecord(t, "2026-12-20T02:59:59Z", "0.200", "blocked", "", "3"),
					culpritRecord(t, "2026-12-20T03:30:00Z", "0.400", "blocked", "", "4"),
				}
			},
			summary:  "4 stalls held the editor 0.9 s. The host's sleep, 0.0 s in 0 stalls, is taken out.",
			culprits: []string{"0.6 66.7% 2 0.40 blocked", "0.3 33.3% 2 0.20 native"},
			versions: []string{"1.0 0.1 1 0.10 native", "2.0 0.4 2 0.20 blocked", "1.0 0.4 1 0.40 blocked"},
		},
		{
			name: "a stall while the daemon could not tell the version is of an unknown one",
			records: func(t *testing.T) []record {
				withdrawn := stallRecord(t, "daemon", "daemon.deployed_version", "the deployed version could not be resolved; it is withdrawn until it can",
					"2026-12-20T02:00:00Z", map[string]any{"checkout": "/repo", "error": "git failed"})
				withdrawn.Level = "error"
				return []record{
					versionRecord(t, "2026-12-20T01:00:00Z", "0.1.0"),
					withdrawn,
					culpritRecord(t, "2026-12-20T01:30:00Z", "0.500", "native", "", "1"),
					culpritRecord(t, "2026-12-20T03:00:00Z", "0.500", "native", "", "2"),
				}
			},
			summary:  "2 stalls held the editor 1.0 s. The host's sleep, 0.0 s in 0 stalls, is taken out.",
			culprits: []string{"1.0 100.0% 2 0.50 native"},
			versions: []string{"1.0 0.5 1 0.50 native", "2.0 0.5 1 0.50 native"},
		},
		{
			name: "past the window's end only the sleep of its own stalls counts",
			records: func(t *testing.T) []record {
				return []record{
					culpritRecord(t, "2026-12-20T03:59:59Z", "9.000", "blocked", "", "1"),
					sleptRecord(t, "2026-12-20T04:00:01Z", "8.000", "1"),
					culpritRecord(t, "2026-12-20T04:00:02Z", "5.000", "native", "", "2"),
					versionRecord(t, "2026-12-20T04:00:03Z", "0.2.0"),
				}
			},
			summary:  "1 stalls held the editor 1.0 s. The host's sleep, 8.0 s in 1 stalls, is taken out.",
			culprits: []string{"1.0 100.0% 1 1.00 blocked"},
			versions: []string{"4.0 1.0 1 1.00 blocked"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			since, err := time.Parse(time.RFC3339, window)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			renderer := newRenderer(renderOptions{mode: "stalls", since: since, until: since.Add(4 * time.Hour)}, &out)

			// Act
			for _, rec := range tt.records(t) {
				if err := renderer.add(rec); err != nil {
					t.Fatal(err)
				}
			}
			if err := renderer.finish(nil); err != nil {
				t.Fatal(err)
			}

			// Assert
			want := append([]string{tt.summary, "", "SECONDS SHARE STALLS LONGEST CULPRIT"}, tt.culprits...)
			want = append(want, "", "VERSION DEPLOYED HOURS SECONDS STALLS LONGEST WORST CULPRIT")
			rows := tableRows(out.String())
			if len(rows) != len(want)+len(tt.versions) {
				t.Fatalf("got %d rows, want %d:\n%s", len(rows), len(want)+len(tt.versions), out.String())
			}
			for i, row := range want {
				if rows[i] != row {
					t.Errorf("row %d = %q, want %q", i, rows[i], row)
				}
			}
			for i, row := range tt.versions {
				if got := rows[len(want)+i]; !strings.HasSuffix(got, " "+row) {
					t.Errorf("version row %d = %q, want it to end %q", i, got, row)
				}
			}
		})
	}
}

func TestStallsNameEachVersionOnceAndTheTimeBeforeTheFirstUnknown(t *testing.T) {
	// Arrange
	renderer := &stallsRenderer{until: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)}
	for _, rec := range []record{
		versionRecord(t, "2026-12-20T03:00:00Z", "0.2.0"),
		versionRecord(t, "2026-12-20T01:00:00Z", "0.1.0"),
		versionRecord(t, "2026-12-20T01:30:00Z", "0.1.0"),
	} {
		if err := renderer.add(rec); err != nil {
			t.Fatal(err)
		}
	}

	// Act
	var names []string
	for _, period := range renderer.periods() {
		names = append(names, period.name)
	}

	// Assert
	if got := strings.Join(names, " "); got != "unknown 0.1.0 0.2.0" {
		t.Fatalf("periods = %q, want %q", got, "unknown 0.1.0 0.2.0")
	}
}

func TestStallsRefuseARecordTheyCannotRank(t *testing.T) {
	const at = "2026-12-20T01:00:00Z"
	tests := []struct {
		name string
		rec  func(t *testing.T) record
		want string
	}{
		{"a stall with no seconds", func(t *testing.T) record { return culpritRecord(t, at, "soon", "native", "", "1") }, "has no seconds in seconds"},
		{"a stall with no source", func(t *testing.T) record { return culpritRecord(t, at, "0.100", "", "", "1") }, "has no source"},
		{"a sleep with no length", func(t *testing.T) record { return sleptRecord(t, at, "", "1") }, "has no slept in seconds"},
		{"a deploy with no version", func(t *testing.T) record { return versionRecord(t, at, "") }, "has no version"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			err := (&stallsRenderer{until: time.Now(), slept: make(map[stallEnd]float64)}).add(tt.rec(t))

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), at) {
				t.Fatalf("add() = %v, want an error naming %s that says %q", err, at, tt.want)
			}
		})
	}
}

// lineWith is a record's JSONL with CONTEXT, and EXTRA fields after it.
func lineWith(context, extra string) string {
	return `{"timestamp":"2026-09-10T10:01:00Z","runtime":"daemon","level":"info","verbosity":"normal","operation":"op","message":"said x","context":` + context + extra + `}`
}

func mustParse(t *testing.T, line string) record {
	t.Helper()
	rec, err := parseRecord([]byte(line), 1)
	if err != nil {
		t.Fatalf("parseRecord(%s): %v", line, err)
	}
	return rec
}

func TestReadCount(t *testing.T) {
	const first, last = `"first_repeat":"2026-09-10T10:00:10Z"`, `"last_repeat":"2026-09-10T10:00:50Z"`
	tests := []struct {
		name    string
		context string
		want    int
		wantErr string
	}{
		{name: "a record with none of the fields", context: `{}`},
		{name: "a call's own field of the same name", context: `{"repeats":4}`},
		{name: "a count with no last repeat", context: `{"repeats":4,` + first + `}`},
		{name: "a count with no first repeat", context: `{"repeats":4,` + last + `}`},
		{name: "a count", context: `{"repeats":4,` + first + `,` + last + `}`, want: 4},
		{name: "a count of nothing", context: `{"repeats":0,` + first + `,` + last + `}`, wantErr: "repeats 0, which is no count"},
		{name: "a count in part", context: `{"repeats":1.5,` + first + `,` + last + `}`, wantErr: "repeats 1.5, which is no count"},
		{name: "a count in words", context: `{"repeats":"four",` + first + `,` + last + `}`, wantErr: "repeats four, which is no count"},
		{name: "a first repeat that is no instant", context: `{"repeats":4,"first_repeat":7,` + last + `}`, wantErr: "first_repeat 7, which is no instant"},
		{name: "a last repeat that is no instant", context: `{"repeats":4,` + first + `,"last_repeat":"later"}`, wantErr: "last_repeat later, which is no instant"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			rec, err := parseRecord([]byte(lineWith(tt.context, "")), 1)

			// Assert
			if (err == nil) != (tt.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if rec.repeats != tt.want {
				t.Fatalf("repeats = %d, want %d", rec.repeats, tt.want)
			}
		})
	}
}

func TestRepetitionSaysHowManyAndWhen(t *testing.T) {
	at := time.Date(2026, 9, 10, 10, 0, 10, 0, time.Local)
	tests := []struct {
		name string
		rec  record
		want string
	}{
		{name: "a record that counts nothing", rec: record{}, want: ""},
		{name: "one repeat", rec: record{repeats: 1, firstRepeat: at, lastRepeat: at},
			want: " (repeated 1 more time, from 10:00:10.000000 to 10:00:10.000000)"},
		{name: "several", rec: record{repeats: 4, firstRepeat: at, lastRepeat: at.Add(40 * time.Second)},
			want: " (repeated 4 more times, from 10:00:10.000000 to 10:00:50.000000)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.rec.repetition()

			// Assert
			if got != tt.want {
				t.Fatalf("repetition = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFieldValueOfATemplate(t *testing.T) {
	tests := []struct {
		name, field, line, want string
	}{
		{"a template", "template", lineWith(`{}`, `,"site":"0123456789ab","template":"said {what}"`), "said {what}"},
		{"a site with no template says its message is it", "template", lineWith(`{}`, `,"site":"0123456789ab"`), "said x"},
		{"a record that names no site has none", "template", lineWith(`{}`, ""), ""},
		{"a site", "site", lineWith(`{}`, `,"site":"0123456789ab"`), "0123456789ab"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := fieldValue(mustParse(t, tt.line), tt.field)

			// Assert
			if got != tt.want {
				t.Fatalf("fieldValue(%s) = %q, want %q", tt.field, got, tt.want)
			}
		})
	}
}

// aCount is the count of a record repeated 4 more times at LEVEL.
func aCount(t *testing.T, level string) record {
	t.Helper()
	line := lineWith(`{"repeats":4,"first_repeat":"2026-09-10T10:00:10Z","last_repeat":"2026-09-10T10:00:50Z"}`, "")
	return mustParse(t, strings.Replace(line, `"info"`, `"`+level+`"`, 1))
}

func TestEveryModeCountsWhatACountRecordStandsFor(t *testing.T) {
	tests := []struct {
		name  string
		mode  string
		level string
		want  func(rec record) string
	}{
		{name: "a harvest adds its repeats", mode: "harvest", level: "warn", want: func(record) string { return "said x   5\n" }},
		{name: "a tally adds its repeats", mode: "tally", level: "info", want: func(record) string { return "5      info   daemon   op\n" }},
		{name: "a sample says them past the truncated message", mode: "sample", level: "info", want: func(rec record) string { return "op sa..." + rec.repetition() + "\n" }},
		{name: "a timeline says them past the truncated message", mode: "timeline", level: "info", want: func(rec record) string { return "op sa..." + rec.repetition() + "\n" }},
		{name: "a human line says them after the message", mode: "human", level: "info", want: func(rec record) string { return "op said x" + rec.repetition() + " context=" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var out strings.Builder
			renderer := newRenderer(renderOptions{mode: tt.mode, sampleN: 2, width: 5}, &out)
			count := aCount(t, tt.level)
			plain := count
			plain.repeats = 0

			// Act
			for _, rec := range []record{plain, count} {
				if err := renderer.add(rec); err != nil {
					t.Fatalf("add: %v", err)
				}
			}
			if err := renderer.finish(nil); err != nil {
				t.Fatalf("finish: %v", err)
			}

			// Assert
			if want := tt.want(count); !strings.Contains(out.String(), want) {
				t.Fatalf("printed %q, want %q in it", out.String(), want)
			}
		})
	}
}

// TestTheVocabularyNamesTheFieldsACountIsReadBy pins this standalone file's
// names to the contract every writer that folds is held to.
func TestTheVocabularyNamesTheFieldsACountIsReadBy(t *testing.T) {
	// Arrange
	raw, err := os.ReadFile("../../src/proto/vocab/log-repeats.json")
	if err != nil {
		t.Fatal(err)
	}
	var vocabulary struct {
		CountFields map[string]string `json:"count_fields"`
	}

	// Act
	if err := json.Unmarshal(raw, &vocabulary); err != nil {
		t.Fatal(err)
	}

	// Assert
	want := map[string]string{"repeats": fieldRepeats, "first_repeat": fieldFirstRepeat, "last_repeat": fieldLastRepeat}
	if !reflect.DeepEqual(vocabulary.CountFields, want) {
		t.Errorf("count_fields = %v, want the names this file reads, %v", vocabulary.CountFields, want)
	}
}
