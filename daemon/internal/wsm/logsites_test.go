package wsm

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/sqlrows"
)

// logSiteHour is the hour every tally row of these tests falls in.
var logSiteHour = time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)

// fixedNow is a clock that always answers AT.
func fixedNow(at time.Time) func() time.Time { return func() time.Time { return at } }

// logSiteCount is one count of site KEY at LEVEL credited to DEPLOY, seen once
// at SEEN with MESSAGE as its sample.
func logSiteCount(deploy time.Time, key, level string, seen time.Time, message string) LogSiteCount {
	return LogSiteCount{
		Deploy: deploy, Site: key, Level: level, Bucket: seen.Truncate(time.Hour),
		Runtime: "daemon", Template: "said {what}", Operation: "daemon.test", Count: 1,
		FirstSeen: seen, LastSeen: seen, SampleMessage: message, SampleContext: `{"what":"x"}`,
	}
}

// recordedError reports whether LOG holds an ERROR record of OPERATION.
func recordedError(log *dlog.TestLogger, operation string) bool {
	_, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: operation})
	return ok
}

// tally adds one chunk to S, failing the test on an error, and answers
// whether it applied.
func tally(t *testing.T, s *store, c LogSiteChunk) bool {
	t.Helper()
	applied, err := s.TallyLogSites(context.Background(), c)
	if err != nil {
		t.Fatalf("TallyLogSites: %v", err)
	}
	return applied
}

// allLogSiteRows answers every row S keeps.
func allLogSiteRows(t *testing.T, s *store) []LogSiteRow {
	t.Helper()
	rows, err := s.LogSiteRows(context.Background(), time.Unix(0, 0), logSiteHour.Add(1000*time.Hour), LogSiteLevels)
	if err != nil {
		t.Fatalf("LogSiteRows: %v", err)
	}
	return rows
}

func TestTheLogSiteDeploysStartWithTheDeployBeforeEveryRecordedOne(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	deploys, err := s.LogSiteDeploys(context.Background())

	// Assert
	if err != nil || !reflect.DeepEqual(deploys, []time.Time{sqlrows.FromNanos(0)}) {
		t.Fatalf("LogSiteDeploys = (%v, %v), want only the instant-0 deploy", deploys, err)
	}
}

func TestRecordLogSiteDeployRecordsTheInstantTakenInItsTransaction(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	at, err := s.RecordLogSiteDeploy(context.Background(), fixedNow(logSiteHour))

	// Assert
	deploys, _ := s.LogSiteDeploys(context.Background())
	if err != nil || !at.Equal(logSiteHour) || len(deploys) != 2 || !deploys[1].Equal(logSiteHour) {
		t.Fatalf("RecordLogSiteDeploy = (%v, %v), deploys %v; want the deploy at %v recorded", at, err, deploys, logSiteHour)
	}
}

func TestRecordLogSiteDeployRefusesAnInstantNotAfterTheLatest(t *testing.T) {
	// Arrange
	s, log := testStore(t)
	if _, err := s.RecordLogSiteDeploy(context.Background(), fixedNow(logSiteHour)); err != nil {
		t.Fatalf("RecordLogSiteDeploy: %v", err)
	}

	// Act
	_, err := s.RecordLogSiteDeploy(context.Background(), fixedNow(logSiteHour))

	// Assert
	deploys, _ := s.LogSiteDeploys(context.Background())
	if err == nil || len(deploys) != 2 {
		t.Fatalf("a second deploy at the same instant = %v, deploys %v; want it refused and nothing added", err, deploys)
	}
	if !recordedError(log, "daemon.wsm.record_log_site_deploy") {
		t.Fatalf("records = %+v, want the refusal at ERROR", log.Records())
	}
}

func TestLogSiteSnapshotAnswersTheDeploysAndItsInstant(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	if _, err := s.RecordLogSiteDeploy(context.Background(), fixedNow(logSiteHour)); err != nil {
		t.Fatalf("RecordLogSiteDeploy: %v", err)
	}
	at := logSiteHour.Add(time.Minute)

	mark := logSiteHour.Add(30 * time.Second)
	if _, err := s.RecordLogSiteMark(context.Background(), fixedNow(mark)); err != nil {
		t.Fatalf("RecordLogSiteMark: %v", err)
	}

	// Act
	bounds, snapshot, err := s.LogSiteSnapshot(context.Background(), fixedNow(at))

	// Assert
	want := LogSiteBoundaries{Deploys: []time.Time{sqlrows.FromNanos(0), sqlrows.FromNanos(sqlrows.Nanos(logSiteHour))}, Marks: []time.Time{sqlrows.FromNanos(sqlrows.Nanos(mark))}}
	if err != nil || !snapshot.Equal(at) || !reflect.DeepEqual(bounds, want) {
		t.Fatalf("LogSiteSnapshot = (%v, %v, %v), want %v at %v", bounds, snapshot, err, want, at)
	}
}

func TestRecordLogSiteMarkRecordsTheInstantTakenInItsTransaction(t *testing.T) {
	tests := []struct {
		name  string
		marks []time.Time
	}{
		{name: "one mark", marks: []time.Time{logSiteHour.Add(time.Minute)}},
		{name: "two marks at one instant are one", marks: []time.Time{logSiteHour.Add(time.Minute), logSiteHour.Add(time.Minute)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)

			// Act
			var err error
			for _, m := range tt.marks {
				var at time.Time
				if at, err = s.RecordLogSiteMark(context.Background(), fixedNow(m)); err != nil || !at.Equal(m) {
					t.Fatalf("RecordLogSiteMark = (%v, %v), want %v", at, err, m)
				}
			}

			// Assert
			bounds, _, err := s.LogSiteSnapshot(context.Background(), fixedNow(logSiteHour.Add(time.Hour)))
			if err != nil || !reflect.DeepEqual(bounds.Marks, []time.Time{sqlrows.FromNanos(sqlrows.Nanos(tt.marks[0]))}) {
				t.Fatalf("marks = (%v, %v), want the one mark at %v", bounds.Marks, err, tt.marks[0])
			}
		})
	}
}

func TestRecordLogSiteMarkRefusesAnInstantNotAfterTheEpoch(t *testing.T) {
	// Arrange
	s, log := testStore(t)

	// Act
	_, err := s.RecordLogSiteMark(context.Background(), fixedNow(time.Time{}))

	// Assert
	bounds, _, _ := s.LogSiteSnapshot(context.Background(), fixedNow(logSiteHour))
	if err == nil || len(bounds.Marks) != 0 {
		t.Fatalf("a mark at the zero instant = %v, marks %v; want it refused and nothing added", err, bounds.Marks)
	}
	if !recordedError(log, "daemon.wsm.record_log_site_mark") {
		t.Fatalf("records = %+v, want the refusal at ERROR", log.Records())
	}
}

func TestLogSiteEdgeAtAnswersWhatAnInstantSplitsRowsAt(t *testing.T) {
	deploy, mark := logSiteHour.Add(10*time.Minute), logSiteHour.Add(20*time.Minute)
	tests := []struct {
		name string
		at   time.Time
		want LogSiteEdge
	}{
		{name: "a deploy's start", at: deploy, want: LogSiteEdgeDeploy},
		{name: "a mark", at: mark, want: LogSiteEdgeMark},
		{name: "neither", at: logSiteHour.Add(15 * time.Minute), want: LogSiteEdgeNone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			if _, err := s.RecordLogSiteDeploy(context.Background(), fixedNow(deploy)); err != nil {
				t.Fatalf("RecordLogSiteDeploy: %v", err)
			}
			if _, err := s.RecordLogSiteMark(context.Background(), fixedNow(mark)); err != nil {
				t.Fatalf("RecordLogSiteMark: %v", err)
			}

			// Act
			got, err := s.LogSiteEdgeAt(context.Background(), tt.at)

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("LogSiteEdgeAt(%v) = (%v, %v), want %v", tt.at, got, err, tt.want)
			}
		})
	}
}

func TestPruneLogSiteDeploysDropsTheMarksOfDeploysNoLongerKept(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	a, b, c := logSiteHour, logSiteHour.Add(time.Hour), logSiteHour.Add(2*time.Hour)
	old, kept := a.Add(-time.Minute), b.Add(time.Minute)
	for _, m := range []time.Time{old, kept} {
		if _, err := s.RecordLogSiteMark(context.Background(), fixedNow(m)); err != nil {
			t.Fatalf("RecordLogSiteMark: %v", err)
		}
	}
	for _, at := range []time.Time{a, b, c} {
		if _, err := s.RecordLogSiteDeploy(context.Background(), fixedNow(at)); err != nil {
			t.Fatalf("RecordLogSiteDeploy: %v", err)
		}
	}

	// Act
	_, err := s.PruneLogSiteDeploys(context.Background(), 3)

	// Assert
	bounds, _, _ := s.LogSiteSnapshot(context.Background(), fixedNow(c.Add(time.Hour)))
	if err != nil || !reflect.DeepEqual(bounds.Marks, []time.Time{sqlrows.FromNanos(sqlrows.Nanos(kept))}) {
		t.Fatalf("PruneLogSiteDeploys = %v, marks %v; want only the mark at %v kept", err, bounds.Marks, kept)
	}
}

func TestTallyLogSitesAddsAChunkAndMovesItsCursor(t *testing.T) {
	deploy := sqlrows.FromNanos(0)
	early, late := logSiteHour.Add(time.Minute), logSiteHour.Add(2*time.Minute)
	tests := []struct {
		name        string
		chunks      []LogSiteChunk
		wantApplied []bool
		wantRows    []LogSiteRow
		wantOffset  int64
	}{
		{
			name:        "a first chunk adds its row and moves the cursor to its end",
			chunks:      []LogSiteChunk{{File: "f", Path: "/l/a.log", From: 0, To: 10, Counts: []LogSiteCount{logSiteCount(deploy, "aaaaaaaaaaaa", "info", early, "said x")}}},
			wantApplied: []bool{true},
			wantRows:    []LogSiteRow{{LogSiteCount: logSiteCount(deploy, "aaaaaaaaaaaa", "info", early, "said x")}},
			wantOffset:  10,
		},
		{
			name: "a later chunk adds its count, keeps the first sighting and takes the latest sample",
			chunks: []LogSiteChunk{
				{File: "f", Path: "/l/a.log", From: 0, To: 10, Counts: []LogSiteCount{logSiteCount(deploy, "aaaaaaaaaaaa", "info", early, "said x")}},
				{File: "f", Path: "/l/a.log", From: 10, To: 20, Counts: []LogSiteCount{logSiteCount(deploy, "aaaaaaaaaaaa", "info", late, "said y")}},
			},
			wantApplied: []bool{true, true},
			wantRows: func() []LogSiteRow {
				n := logSiteCount(deploy, "aaaaaaaaaaaa", "info", late, "said y")
				n.Count, n.FirstSeen = 2, early
				return []LogSiteRow{{LogSiteCount: n}}
			}(),
			wantOffset: 20,
		},
		{
			name: "an older record keeps the newer sample",
			chunks: []LogSiteChunk{
				{File: "f", Path: "/l/a.log", From: 0, To: 10, Counts: []LogSiteCount{logSiteCount(deploy, "aaaaaaaaaaaa", "info", late, "said y")}},
				{File: "g", Path: "/l/b.log", From: 0, To: 10, Counts: []LogSiteCount{logSiteCount(deploy, "aaaaaaaaaaaa", "info", early, "said x")}},
			},
			wantApplied: []bool{true, true},
			wantRows: func() []LogSiteRow {
				n := logSiteCount(deploy, "aaaaaaaaaaaa", "info", late, "said y")
				n.Count, n.FirstSeen = 2, early
				return []LogSiteRow{{LogSiteCount: n}}
			}(),
			wantOffset: 10,
		},
		{
			name: "a chunk read from elsewhere than the cursor changes nothing",
			chunks: []LogSiteChunk{
				{File: "f", Path: "/l/a.log", From: 0, To: 10, Counts: []LogSiteCount{logSiteCount(deploy, "aaaaaaaaaaaa", "info", early, "said x")}},
				{File: "f", Path: "/l/a.log", From: 0, To: 10, Counts: []LogSiteCount{logSiteCount(deploy, "aaaaaaaaaaaa", "info", early, "said x")}},
			},
			wantApplied: []bool{true, false},
			wantRows:    []LogSiteRow{{LogSiteCount: logSiteCount(deploy, "aaaaaaaaaaaa", "info", early, "said x")}},
			wantOffset:  10,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)

			// Act
			var applied []bool
			for _, c := range tt.chunks {
				applied = append(applied, tally(t, s, c))
			}

			// Assert
			if !reflect.DeepEqual(applied, tt.wantApplied) {
				t.Errorf("applied = %v, want %v", applied, tt.wantApplied)
			}
			if rows := allLogSiteRows(t, s); !reflect.DeepEqual(rows, tt.wantRows) {
				t.Errorf("rows = %+v, want %+v", rows, tt.wantRows)
			}
			if offset, found, err := s.LogSiteCursor(context.Background(), "f"); err != nil || !found || offset != tt.wantOffset {
				t.Errorf("cursor = (%d, %v, %v), want %d", offset, found, err, tt.wantOffset)
			}
		})
	}
}

func TestTallyLogSitesRefusesAChunkWithNoFileOrSpan(t *testing.T) {
	tests := []struct {
		name  string
		chunk LogSiteChunk
	}{
		{name: "no file", chunk: LogSiteChunk{From: 0, To: 1}},
		{name: "a negative start", chunk: LogSiteChunk{File: "f", From: -1, To: 1}},
		{name: "an end before its start", chunk: LogSiteChunk{File: "f", From: 5, To: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)

			// Act
			applied, err := s.TallyLogSites(context.Background(), tt.chunk)

			// Assert
			if err == nil || applied {
				t.Fatalf("TallyLogSites = (%v, %v), want it refused", applied, err)
			}
			if !recordedError(log, "daemon.wsm.tally_log_sites") {
				t.Fatalf("records = %+v, want the refusal at ERROR", log.Records())
			}
			if _, found, _ := s.LogSiteCursor(context.Background(), tt.chunk.File); found {
				t.Fatal("a refused chunk left a cursor")
			}
		})
	}
}

func TestLogSiteCursorIsAbsentForAFileNeverTallied(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	offset, found, err := s.LogSiteCursor(context.Background(), "never")

	// Assert
	if err != nil || found || offset != 0 {
		t.Fatalf("LogSiteCursor = (%d, %v, %v), want none", offset, found, err)
	}
}

func TestPruneLogSiteDeploysKeepsTheMostRecent(t *testing.T) {
	a, b, c := logSiteHour, logSiteHour.Add(time.Hour), logSiteHour.Add(2*time.Hour)
	tests := []struct {
		name        string
		record      []time.Time
		keep        int
		wantDeploys []time.Time
		wantRemoved int64
	}{
		{name: "fewer deploys than kept prunes nothing", record: []time.Time{a}, keep: 3,
			wantDeploys: []time.Time{sqlrows.FromNanos(0), sqlrows.FromNanos(sqlrows.Nanos(a))}, wantRemoved: 0},
		{name: "a fourth deploy prunes the oldest and its rows", record: []time.Time{a, b, c}, keep: 3,
			wantDeploys: []time.Time{sqlrows.FromNanos(sqlrows.Nanos(a)), sqlrows.FromNanos(sqlrows.Nanos(b)), sqlrows.FromNanos(sqlrows.Nanos(c))}, wantRemoved: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			tally(t, s, LogSiteChunk{File: "f0", From: 0, To: 1, Counts: []LogSiteCount{logSiteCount(sqlrows.FromNanos(0), "aaaaaaaaaaaa", "info", a.Add(-time.Minute), "m")}})
			for i, at := range tt.record {
				if _, err := s.RecordLogSiteDeploy(context.Background(), fixedNow(at)); err != nil {
					t.Fatalf("RecordLogSiteDeploy: %v", err)
				}
				tally(t, s, LogSiteChunk{File: "f" + string(rune('1'+i)), From: 0, To: 1, Counts: []LogSiteCount{logSiteCount(at, "bbbbbbbbbbbb", "info", at, "m")}})
			}

			// Act
			removed, err := s.PruneLogSiteDeploys(context.Background(), tt.keep)

			// Assert
			deploys, _ := s.LogSiteDeploys(context.Background())
			if err != nil || removed != tt.wantRemoved || !reflect.DeepEqual(deploys, tt.wantDeploys) {
				t.Fatalf("PruneLogSiteDeploys = (%d, %v), deploys %v; want %d removed, deploys %v", removed, err, deploys, tt.wantRemoved, tt.wantDeploys)
			}
			for _, r := range allLogSiteRows(t, s) {
				if r.Deploy.Before(deploys[0]) {
					t.Fatalf("row %+v outlived its deploy", r)
				}
			}
		})
	}
}

// recordSpan records a production span of REPO from SINCE to UNTIL, decided or
// still owed.
func recordSpan(t *testing.T, s *store, repo string, since, until time.Time, decided bool) {
	t.Helper()
	var decidedAt any
	decision := ""
	if decided {
		decidedAt, decision = sqlrows.Nanos(until), string(ProductionNothingToDo)
	}
	err := s.write(context.Background(), "test.production_span", dlog.Context{}, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO production_checks (repo_key, span_since, span_until, deploy_at, decided_at, decision) VALUES (?, ?, ?, ?, ?, ?)`,
			repo, sqlrows.Nanos(since), sqlrows.Nanos(until), sqlrows.Nanos(until), decidedAt, decision)
		return err
	})
	if err != nil {
		t.Fatalf("recording the span: %v", err)
	}
}

// hourlyDeploys records N deploys an hour apart from logSiteHour, each firing
// one site at every level, after an info record before them all, and answers
// their starts.
func hourlyDeploys(t *testing.T, s *store, n int) []time.Time {
	t.Helper()
	ctx := context.Background()
	tally(t, s, LogSiteChunk{File: "f", From: 0, To: 1, Counts: []LogSiteCount{logSiteCount(sqlrows.FromNanos(0), "aaaaaaaaaaaa", "info", logSiteHour.Add(-time.Minute), "m")}})
	var out []time.Time
	for i := range n {
		at := sqlrows.FromNanos(sqlrows.Nanos(logSiteHour.Add(time.Duration(i) * time.Hour)))
		if _, err := s.RecordLogSiteDeploy(ctx, fixedNow(at)); err != nil {
			t.Fatalf("RecordLogSiteDeploy: %v", err)
		}
		var counts []LogSiteCount
		for _, level := range LogSiteLevels {
			counts = append(counts, logSiteCount(at, "bbbbbbbbbbbb", level, at, "m"))
		}
		tally(t, s, LogSiteChunk{File: fmt.Sprintf("f%d", i), From: 0, To: 1, Counts: counts})
		out = append(out, at)
	}
	return out
}

func TestPruneLogSiteDeploysKeepsWhatAnUndecidedCheckReadsAndNoMore(t *testing.T) {
	type span struct {
		repo         string
		since, until int
		decided      bool
	}
	tests := []struct {
		name  string
		spans []span
		// wantFrom is the oldest of the six deploys kept, and wantBelow and
		// wantUp how many of them keep rows below the checks' level and from
		// it up.
		wantFrom, wantBelow, wantUp int
	}{
		{name: "no span keeps the kept deploys", wantFrom: 3, wantBelow: 3, wantUp: 3},
		{name: "a decided span keeps nothing past them", spans: []span{{repo: "r", since: 1, until: 2, decided: true}}, wantFrom: 3, wantBelow: 3, wantUp: 3},
		{name: "an undecided span keeps its own warnings and errors", spans: []span{{repo: "r", since: 2, until: 3}}, wantFrom: 2, wantBelow: 3, wantUp: 4},
		{name: "and those of the decided span it is compared with", spans: []span{{repo: "r", since: 1, until: 2, decided: true}, {repo: "r", since: 2, until: 3}},
			wantFrom: 1, wantBelow: 3, wantUp: 5},
		{name: "but not those of the span before that", spans: []span{{repo: "r", since: 0, until: 1, decided: true}, {repo: "r", since: 1, until: 2, decided: true}, {repo: "r", since: 2, until: 3}},
			wantFrom: 1, wantBelow: 3, wantUp: 5},
		{name: "another repository's span is no span before", spans: []span{{repo: "other", since: 0, until: 1, decided: true}, {repo: "r", since: 2, until: 3}},
			wantFrom: 2, wantBelow: 3, wantUp: 4},
		{name: "the oldest of every repository's spans decides", spans: []span{{repo: "other", since: 1, until: 2}, {repo: "r", since: 2, until: 3}},
			wantFrom: 1, wantBelow: 3, wantUp: 5},
		{name: "a span among the kept deploys keeps nothing past them", spans: []span{{repo: "r", since: 4, until: 5}}, wantFrom: 3, wantBelow: 3, wantUp: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			ctx := context.Background()
			s, _ := testStore(t)
			deploys := hourlyDeploys(t, s, 6)
			for _, sp := range tt.spans {
				recordSpan(t, s, sp.repo, deploys[sp.since], deploys[sp.until], sp.decided)
			}
			before := len(allLogSiteRows(t, s))

			// Act
			removed, err := s.PruneLogSiteDeploys(ctx, 3)

			// Assert
			if err != nil {
				t.Fatalf("PruneLogSiteDeploys: %v", err)
			}
			if kept, _ := s.LogSiteDeploys(ctx); !reflect.DeepEqual(kept, deploys[tt.wantFrom:]) {
				t.Fatalf("deploys = %v, want %v", kept, deploys[tt.wantFrom:])
			}
			rows, got := allLogSiteRows(t, s), map[string]int{}
			for _, r := range rows {
				if r.Deploy.Before(deploys[tt.wantFrom]) {
					t.Fatalf("row %+v outlived its deploy", r)
				}
				got[r.Level]++
			}
			want := map[string]int{"debug": tt.wantBelow, "info": tt.wantBelow, "warn": tt.wantUp, "error": tt.wantUp}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("rows by level = %v, want %v", got, want)
			}
			if removed != int64(before-len(rows)) {
				t.Fatalf("removed %d, want the %d rows that went", removed, before-len(rows))
			}
		})
	}
}

func TestPruneLogSiteDeploysOfASpanOlderThanEveryDeployStillPrunesWhatNoCheckReads(t *testing.T) {
	// Arrange: the deploys before the span's were pruned by an earlier build.
	ctx := context.Background()
	s, _ := testStore(t)
	deploys := hourlyDeploys(t, s, 5)
	if _, err := s.PruneLogSiteDeploys(ctx, 4); err != nil {
		t.Fatalf("PruneLogSiteDeploys: %v", err)
	}
	recordSpan(t, s, "r", deploys[0].Add(-time.Hour), deploys[0], false)

	// Act
	_, err := s.PruneLogSiteDeploys(ctx, 3)

	// Assert
	got := map[string]int{}
	for _, r := range allLogSiteRows(t, s) {
		got[r.Level]++
	}
	want := map[string]int{"debug": 3, "info": 3, "warn": 4, "error": 4}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("PruneLogSiteDeploys = %v, rows by level %v; want %v", err, got, want)
	}
}

func TestPruneLogSiteDeploysKeepsTheInstantZeroDeployWholeOrNotAtAll(t *testing.T) {
	// Arrange: the check's span began before the first deploy seen.
	ctx := context.Background()
	s, _ := testStore(t)
	deploys := hourlyDeploys(t, s, 4)
	recordSpan(t, s, "r", deploys[0].Add(-30*time.Minute), deploys[0], false)

	// Act
	_, err := s.PruneLogSiteDeploys(ctx, 3)

	// Assert
	rows := allLogSiteRows(t, s)
	if err != nil || rows[0].Deploy != sqlrows.FromNanos(0) || rows[0].Level != "info" {
		t.Fatalf("PruneLogSiteDeploys = %v, first row %+v; want the instant-0 deploy's info row kept", err, rows[0])
	}
}

func TestPruneLogSiteDeploysRefusesToKeepNone(t *testing.T) {
	// Arrange
	s, log := testStore(t)

	// Act
	_, err := s.PruneLogSiteDeploys(context.Background(), 0)

	// Assert
	deploys, _ := s.LogSiteDeploys(context.Background())
	if err == nil || len(deploys) != 1 {
		t.Fatalf("PruneLogSiteDeploys(0) = %v, deploys %v; want it refused and nothing pruned", err, deploys)
	}
	if !recordedError(log, "daemon.wsm.prune_log_site_deploys") {
		t.Fatalf("records = %+v, want the refusal at ERROR", log.Records())
	}
}

func TestForgetLogSiteCursorsDropsEveryFileNotLive(t *testing.T) {
	tests := []struct {
		name        string
		live        []string
		wantRemoved int64
		wantKept    []string
	}{
		{name: "a gone file's cursor goes", live: []string{"f1"}, wantRemoved: 1, wantKept: []string{"f1"}},
		{name: "no live file drops every cursor", live: nil, wantRemoved: 2},
		{name: "every file live drops nothing", live: []string{"f1", "f2"}, wantRemoved: 0, wantKept: []string{"f1", "f2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			for _, f := range []string{"f1", "f2"} {
				tally(t, s, LogSiteChunk{File: f, From: 0, To: 1})
			}

			// Act
			removed, err := s.ForgetLogSiteCursors(context.Background(), tt.live)

			// Assert
			var kept []string
			for _, f := range []string{"f1", "f2"} {
				if _, found, _ := s.LogSiteCursor(context.Background(), f); found {
					kept = append(kept, f)
				}
			}
			if err != nil || removed != tt.wantRemoved || !reflect.DeepEqual(kept, tt.wantKept) {
				t.Fatalf("ForgetLogSiteCursors = (%d, %v), kept %v; want %d removed, kept %v", removed, err, kept, tt.wantRemoved, tt.wantKept)
			}
		})
	}
}

func TestLogSiteRowsAnswersTheHoursAndLevelsAsked(t *testing.T) {
	deploy := sqlrows.FromNanos(0)
	before, inside, after := logSiteHour.Add(-time.Minute), logSiteHour.Add(time.Minute), logSiteHour.Add(time.Hour+time.Minute)
	tests := []struct {
		name     string
		levels   []string
		wantKeys []string
	}{
		{name: "every level answers every row of the hour", levels: LogSiteLevels, wantKeys: []string{"bbbbbbbbbbbb", "cccccccccccc"}},
		{name: "a level leaves out the others", levels: []string{"error"}, wantKeys: []string{"cccccccccccc"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			tally(t, s, LogSiteChunk{File: "f", From: 0, To: 1, Counts: []LogSiteCount{
				logSiteCount(deploy, "aaaaaaaaaaaa", "info", before, "m"),
				logSiteCount(deploy, "bbbbbbbbbbbb", "info", inside, "m"),
				logSiteCount(deploy, "cccccccccccc", "error", inside, "m"),
				logSiteCount(deploy, "dddddddddddd", "info", after, "m"),
			}})

			// Act
			rows, err := s.LogSiteRows(context.Background(), logSiteHour, logSiteHour.Add(time.Hour), tt.levels)

			// Assert
			var keys []string
			for _, r := range rows {
				keys = append(keys, r.Site)
			}
			if err != nil || !reflect.DeepEqual(keys, tt.wantKeys) {
				t.Fatalf("LogSiteRows = (%v, %v), want %v", keys, err, tt.wantKeys)
			}
		})
	}
}

func TestLogSiteRowsRefusesAReadNamingNoLevel(t *testing.T) {
	// Arrange
	s, log := testStore(t)

	// Act
	_, err := s.LogSiteRows(context.Background(), logSiteHour, logSiteHour.Add(time.Hour), nil)

	// Assert
	if err == nil || !recordedError(log, "daemon.wsm.log_site_rows") {
		t.Fatalf("LogSiteRows with no level = %v, records %+v; want it refused at ERROR", err, log.Records())
	}
}

func TestLogSitesKeptFromAnswersHowFarBackEachLevelReads(t *testing.T) {
	checks := []string{"warn", "error"}
	quiet := func(t *testing.T, s *store) {
		if _, err := s.RecordLogSiteDeploy(context.Background(), fixedNow(logSiteHour.Add(10*time.Minute))); err != nil {
			t.Fatalf("RecordLogSiteDeploy: %v", err)
		}
		recordDeploysAfter(t, s, 2)
		if _, err := s.PruneLogSiteDeploys(context.Background(), 3); err != nil {
			t.Fatalf("PruneLogSiteDeploys: %v", err)
		}
	}
	heldFarBack := func(t *testing.T, s *store) {
		deploys := hourlyDeploys(t, s, 6)
		recordSpan(t, s, "r", deploys[1], deploys[2], false)
		if _, err := s.PruneLogSiteDeploys(context.Background(), 3); err != nil {
			t.Fatalf("PruneLogSiteDeploys: %v", err)
		}
	}
	tests := []struct {
		name      string
		arrange   func(t *testing.T, s *store)
		levels    []string
		wantFound bool
		want      time.Time
	}{
		{name: "a tally with no deploy and no row answers none", arrange: func(*testing.T, *store) {}, levels: LogSiteLevels},
		{name: "before any deploy, the earliest row's hour", arrange: func(t *testing.T, s *store) {
			tally(t, s, LogSiteChunk{File: "f", From: 0, To: 1, Counts: []LogSiteCount{
				logSiteCount(sqlrows.FromNanos(0), "aaaaaaaaaaaa", "info", logSiteHour.Add(90*time.Minute), "m"),
				logSiteCount(sqlrows.FromNanos(0), "bbbbbbbbbbbb", "info", logSiteHour.Add(10*time.Minute), "m"),
			}})
		}, levels: LogSiteLevels, wantFound: true, want: logSiteHour},
		{name: "a deploy that fired nothing is kept all the same", arrange: quiet, levels: checks, wantFound: true, want: logSiteHour.Add(10 * time.Minute)},
		{name: "the checks' levels read back to what a check holds", arrange: heldFarBack, levels: checks, wantFound: true, want: logSiteHour.Add(time.Hour)},
		{name: "every level reads back only to the deploys kept whole", arrange: heldFarBack, levels: LogSiteLevels, wantFound: true, want: logSiteHour.Add(3 * time.Hour)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			tt.arrange(t, s)

			// Act
			from, found, err := s.LogSitesKeptFrom(context.Background(), 3, tt.levels)

			// Assert
			if err != nil || found != tt.wantFound || (found && !from.Equal(tt.want)) {
				t.Fatalf("LogSitesKeptFrom = (%v, %v, %v), want (%v, %v)", from, found, err, tt.want, tt.wantFound)
			}
		})
	}
}

// recordDeploysAfter records N deploys an hour apart, from the hour after
// logSiteHour, that fire nothing.
func recordDeploysAfter(t *testing.T, s *store, n int) {
	t.Helper()
	for i := range n {
		if _, err := s.RecordLogSiteDeploy(context.Background(), fixedNow(logSiteHour.Add(time.Duration(i+1)*time.Hour))); err != nil {
			t.Fatalf("RecordLogSiteDeploy: %v", err)
		}
	}
}

func TestLogSitesKeptFromRefusesAReadNamingNoDeployOrNoLevel(t *testing.T) {
	tests := []struct {
		name   string
		keep   int
		levels []string
	}{
		{name: "no deploy kept", keep: 0, levels: LogSiteLevels},
		{name: "no level", keep: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)

			// Act
			_, _, err := s.LogSitesKeptFrom(context.Background(), tt.keep, tt.levels)

			// Assert
			if err == nil || !recordedError(log, "daemon.wsm.log_sites_kept_from") {
				t.Fatalf("LogSitesKeptFrom = %v, records %+v; want it refused at ERROR", err, log.Records())
			}
		})
	}
}

func TestLogSiteInstantsReadsOneInstantColumnInOrder(t *testing.T) {
	tests := []struct {
		name    string
		query   string
		want    []time.Time
		wantErr bool
	}{
		{name: "the deploys, oldest first", query: `SELECT started_at FROM log_site_deploys ORDER BY started_at`,
			want: []time.Time{sqlrows.FromNanos(0), sqlrows.FromNanos(sqlrows.Nanos(logSiteHour))}},
		{name: "no row answers none", query: `SELECT at FROM log_site_marks ORDER BY at`},
		{name: "a query that does not run fails", query: `SELECT at FROM no_such_table`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			if _, err := s.RecordLogSiteDeploy(context.Background(), fixedNow(logSiteHour)); err != nil {
				t.Fatalf("RecordLogSiteDeploy: %v", err)
			}

			// Act
			got, err := logSiteInstants(context.Background(), s.db(), tt.query)

			// Assert
			if (err != nil) != tt.wantErr || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("logSiteInstants = (%v, %v), want %v (error %v)", got, err, tt.want, tt.wantErr)
			}
		})
	}
}
