package merge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/logsites"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
)

// rec is a log record of OP and MSG at LEVEL, its raw line naming them.
func rec(level, op, msg string) LogRecord {
	return LogRecord{Level: level, Operation: op, Message: msg, Raw: fmt.Sprintf(`{"level":%q,"operation":%q,"message":%q}`, level, op, msg)}
}

func TestParseLogLinesKeepsEachRecordVerbatim(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		want    []LogRecord
		wantErr bool
	}{
		{name: "records, with the reader's own account between them", text: "{\"level\":\"warn\",\"operation\":\"a\",\"message\":\"m\"}\nlogs: sink unreadable\n\n",
			want: []LogRecord{{Level: "warn", Operation: "a", Message: "m", Raw: `{"level":"warn","operation":"a","message":"m"}`}}},
		{name: "a record naming its log site", text: "{\"level\":\"warn\",\"operation\":\"a\",\"message\":\"m\",\"site\":\"f72729174ed6\"}\n",
			want: []LogRecord{{Level: "warn", Operation: "a", Message: "m", Site: "f72729174ed6", Raw: `{"level":"warn","operation":"a","message":"m","site":"f72729174ed6"}`}}},
		{name: "nothing logged", text: ""},
		{name: "a record that does not decode", text: "{\"level\":", wantErr: true},
		{name: "a record marked transient is left out", text: "{\"level\":\"warn\",\"operation\":\"daemon.ghclient.get\",\"message\":\"GitHub could not be reached\",\"context\":{\"transient\":true}}\n"},
		{name: "a record marked not transient is kept",
			text: "{\"level\":\"warn\",\"operation\":\"a\",\"message\":\"m\",\"context\":{\"transient\":false}}\n",
			want: []LogRecord{{Level: "warn", Operation: "a", Message: "m", Raw: `{"level":"warn","operation":"a","message":"m","context":{"transient":false}}`}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := ParseLogLines(tt.text)

			// Assert
			if (err != nil) != tt.wantErr || fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Fatalf("ParseLogLines = (%+v, %v), want %+v (error %v)", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

// recAt is rec, written by log site SITE.
func recAt(site, level, op, msg string) LogRecord {
	r := rec(level, op, msg)
	r.Site = site
	return r
}

func TestSortFindingsMarksEachGroupNewOrSeenBefore(t *testing.T) {
	// Arrange: the shim's site logged another value before, and the merge's
	// group was written by two sites, one of them seen before at two levels.
	window := []LogRecord{
		recAt("reap", "warn", "daemon.reap", "slow pass"),
		recAt("boom", "error", "daemon.merge", "boom"),
		recAt("reap", "warn", "daemon.reap", "slow pass"),
		recAt("tail", "warn", "daemon.shim", "tail lag 9s"),
		recAt("reap", "error", "daemon.reap", "slow pass"),
		recAt("boom2", "error", "daemon.merge", "boom"),
		recAt("boom2", "error", "daemon.merge", "boom"),
		rec("warn", "stderr", "a line of no site"),
	}
	before := []logsites.Site{{Key: "tail", Level: "warn", Count: 2}, {Key: "boom2", Level: "warn", Count: 3}, {Key: "boom2", Level: "error", Count: 4}, {Key: "", Count: 5}}

	// Act
	got := SortFindings(window, before)

	// Assert: NEW first, the most severe and frequent first among them; the
	// group's level is its most severe record's.
	want := []FindingGroup{
		{Operation: "daemon.reap", Message: "slow pass", Level: "error", Count: 3, Sample: rec("warn", "daemon.reap", "slow pass").Raw},
		{Operation: "stderr", Message: "a line of no site", Level: "warn", Count: 1, Sample: rec("warn", "stderr", "a line of no site").Raw},
		{Operation: "daemon.merge", Message: "boom", Level: "error", Count: 3, Before: 7, Sample: rec("error", "daemon.merge", "boom").Raw},
		{Operation: "daemon.shim", Message: "tail lag 9s", Level: "warn", Count: 1, Before: 2, Sample: rec("warn", "daemon.shim", "tail lag 9s").Raw},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("SortFindings = %+v\nwant %+v", got, want)
	}
}

func TestTheIntakesBriefSortsTheWindowAgainstTheTallyOfTheSpanBeforeTheDeploy(t *testing.T) {
	oldest := deployStarted.Add(time.Hour)
	tests := []struct {
		name string
		// before is what the tally answers of the span before the window.
		before    logsites.Answer
		beforeErr error
		wantClass deploystate.WindowClass
		wantErr   string
		wantInfo  bool
	}{
		{name: "a site that fired before is seen before", before: logsites.Answer{Sites: []logsites.Site{{Key: "tail", Count: 2}}}, wantClass: deploystate.WindowSeenBefore},
		{name: "a site that did not is new", wantClass: deploystate.WindowNew},
		{name: "a span the tally no longer keeps leaves the group new", beforeErr: &logsites.UnrecordedWindowError{Oldest: oldest}, wantClass: deploystate.WindowNew, wantInfo: true},
		{name: "a tally that cannot be read fails the brief", beforeErr: errors.New("database is locked"), wantErr: "read the log sites of the span before the window: database is locked"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the window's own tally counts a flood.
			h := checked(t)
			owe(t, h)
			var spans [][2]time.Time
			h.logRecords = func(since, until time.Time) ([]LogRecord, error) {
				spans = append(spans, [2]time.Time{since, until})
				return []LogRecord{recAt("tail", "warn", "daemon.shim", "tail lag")}, nil
			}
			h.sites.answers[deployStarted] = logsites.Answer{Sites: []logsites.Site{{Key: "tail", Count: 600_000}, {Key: "other", Count: 1}}}
			h.sites.ending = map[time.Time]tallied{deployStarted: {answer: tt.before, err: tt.beforeErr}}
			q, ok, err := h.o.checkedQueueOf(context.Background(), deployCheckKey(h))
			if err != nil || !ok {
				t.Fatalf("checkedQueueOf = (%v, %v)", ok, err)
			}

			// Act
			_, window, _, err := h.o.intakeBrief(context.Background(), q, *owedCheck(t, h))

			// Assert: only the window is read from the raw logs, told how many
			// records it holds.
			if len(spans) != 1 || !spans[0][0].Equal(deployStarted) || !slices.Equal(h.logsExpected, []int64{600_001}) {
				t.Fatalf("read the raw logs over %v expecting %v, want the window alone expecting 600001", spans, h.logsExpected)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("intakeBrief = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if want := deployStarted.Add(-window.Through.Sub(deployStarted)); len(h.sites.asked) != 2 || !h.sites.asked[1].Equal(want) {
				t.Fatalf("asked the tally from %v, want the span before to start at %v, as long as the window", h.sites.asked, want)
			}
			if err != nil || len(window.Groups) != 1 || window.Groups[0].Class != tt.wantClass {
				t.Fatalf("intakeBrief = %v with groups %+v, want one %s", err, window.Groups, tt.wantClass)
			}
			_, told := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opDeployCheck,
				Message: "the log-site tally keeps no row of the span before the window; every group of the window stands as new"})
			if told != tt.wantInfo {
				t.Fatalf("the lost span recorded = %t, want %t", told, tt.wantInfo)
			}
		})
	}
}

func TestAWindowThatCannotBeCountedEscalatesTheCheck(t *testing.T) {
	// Arrange
	h := checked(t)
	owe(t, h)
	h.sites.errs[deployStarted] = errors.New("database is locked")

	// Act
	h.o.Check(context.Background())

	// Assert
	assertBriefFailureEscalated(t, h, "the deploy check's brief could not be composed", "count the deploy's window: database is locked")
}

func TestTheIntakesBriefStatesTheDeployAndNothingTheWindowHolds(t *testing.T) {
	// Arrange: a window holding a warning and an error.
	h := checked(t)
	owe(t, h)
	h.logRecords = func(time.Time, time.Time) ([]LogRecord, error) {
		return []LogRecord{rec("warn", "daemon.shim", "tail lag"), rec("error", "daemon.merge", "boom")}, nil
	}
	q, _, _ := h.o.checkedQueueOf(context.Background(), deployCheckKey(h))

	// Act
	_, window, _, err := h.o.intakeBrief(context.Background(), q, *owedCheck(t, h))

	// Assert: the brief's values name the deploy and where to look, and none
	// of them carries a record; the window the store keeps still holds both
	// groups.
	if err != nil {
		t.Fatalf("intakeBrief = %v", err)
	}
	values := h.briefValues[len(h.briefValues)-1]
	var names []string
	for name, value := range values {
		names = append(names, name)
		if strings.Contains(value, "boom") || strings.Contains(value, "tail lag") {
			t.Fatalf("the brief's %s carries a record of the window: %q", name, value)
		}
	}
	sort.Strings(names)
	if got := strings.Join(names, ","); got != "digest,ending,gate_log,occasion,race_findings,window_started" {
		t.Fatalf("the brief was given %s", got)
	}
	if !strings.HasPrefix(values["occasion"], "A deploy of ") || !strings.Contains(values["occasion"], deployStarted.UTC().Format(time.RFC3339)) {
		t.Fatalf("occasion %q; want it to name the deploy and its start", values["occasion"])
	}
	if values["window_started"] != deployStarted.UTC().Format(time.RFC3339) || len(window.Groups) != 2 {
		t.Fatalf("window_started %q and %d stored groups; want the deploy's start and both groups kept", values["window_started"], len(window.Groups))
	}
}

// TestTheIntakesWindowEndsAtALogSiteMark pins that where a deploy check
// reads to is a mark, so the production span starting there is read from
// the tally exactly.
func TestTheIntakesWindowEndsAtALogSiteMark(t *testing.T) {
	// Arrange
	h := checked(t)
	owe(t, h)
	h.logRecords = func(time.Time, time.Time) ([]LogRecord, error) { return nil, nil }
	q, _, _ := h.o.checkedQueueOf(context.Background(), deployCheckKey(h))

	// Act
	_, window, _, err := h.o.intakeBrief(context.Background(), q, *owedCheck(t, h))

	// Assert
	if err != nil {
		t.Fatalf("intakeBrief = %v", err)
	}
	edge, err := h.db.checks().LogSiteEdgeAt(context.Background(), window.Through)
	if err != nil || edge != deploystate.LogSiteEdgeMark {
		t.Fatalf("LogSiteEdgeAt(%v) = (%v, %v), want the window's end a mark", window.Through, edge, err)
	}
}

func TestAWindowWhoseEndCannotBeMarkedEscalatesTheCheck(t *testing.T) {
	// Arrange
	h := checked(t)
	owe(t, h)
	h.db.markErr = errors.New("database is locked")

	// Act
	h.o.Check(context.Background())

	// Assert
	assertBriefFailureEscalated(t, h, "the deploy check's brief could not be composed", "database is locked")
}

func TestAWindowThatCannotBeReadEscalatesTheCheck(t *testing.T) {
	// Arrange
	h := checked(t)
	owe(t, h)
	h.logRecords = func(time.Time, time.Time) ([]LogRecord, error) { return nil, errors.New("logs.sh exited 2") }

	// Act
	h.o.Check(context.Background())

	// Assert
	assertBriefFailureEscalated(t, h, "the deploy check's brief could not be composed", "logs.sh exited 2")
}

func TestDigestSitesGroupsTheWindowByLoggingSite(t *testing.T) {
	// Arrange: one site logging about two workspaces, another at two levels.
	window := []LogRecord{
		rec("warn", "daemon.shim", "tail lag on ws-a"),
		rec("error", "daemon.merge", "boom"),
		rec("warn", "daemon.shim", "tail lag on ws-b"),
		rec("warn", "daemon.merge", "slow"),
		rec("warn", "daemon.shim", "tail lag on ws-c"),
	}

	// Act
	got := DigestSites(window)

	// Assert: errors first, then by count; a site's differing messages are
	// one line, and its sample is its first record.
	var lines []string
	for _, site := range got {
		lines = append(lines, fmt.Sprintf("%s %s %d", site.Level, site.Operation, site.Count))
	}
	if want := "error daemon.merge 1|warn daemon.shim 3|warn daemon.merge 1"; strings.Join(lines, "|") != want {
		t.Fatalf("DigestSites = %v, want %s", lines, want)
	}
	if got[1].Sample != window[0].Raw {
		t.Fatalf("the shim site's sample is %q, want its first record %q", got[1].Sample, window[0].Raw)
	}
}

func TestRenderDigestStatesEachSitesCountAndSample(t *testing.T) {
	cases := []struct {
		name  string
		sites []DigestSite
		left  []LeftOut
		want  []string
	}{
		{name: "a kind that was left out is stated with its count and why",
			left: []LeftOut{{Kind: deploystate.IgnoredRecordKind{Operation: "daemon.ghclient.post", MessageContains: "Parent comment not found", Why: "GitHub's own"}, Count: 3}},
			want: []string{"    3  daemon.ghclient.post  \"Parent comment not found\"  GitHub's own\n"}},
		{name: "each site is one table line and one sample",
			sites: []DigestSite{{Level: "error", Operation: "daemon.merge", Count: 2, Sample: `{"operation":"daemon.merge"}`}},
			want:  []string{"    2  error  daemon.merge\n", "\n{\"operation\":\"daemon.merge\"}\n"}},
		{name: "a window with no site still states its span",
			want: []string{"Warnings and errors from 2026-11-19T17:00:00Z through 2026-11-19T18:00:00Z"}},
	}
	since := time.Date(2026, 11, 19, 17, 0, 0, 0, time.UTC)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := RenderDigest(tc.sites, tc.left, since, since.Add(time.Hour))

			// Assert
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Fatalf("RenderDigest = %q, want it to hold %q", got, want)
				}
			}
		})
	}
}

func TestTheIntakesBriefNamesADigestItWroteOfTheWindow(t *testing.T) {
	// Arrange
	h := checked(t)
	owe(t, h)
	h.logRecords = func(time.Time, time.Time) ([]LogRecord, error) {
		return []LogRecord{rec("error", "daemon.merge", "boom")}, nil
	}
	q, _, _ := h.o.checkedQueueOf(context.Background(), deployCheckKey(h))

	// Act
	_, _, _, err := h.o.intakeBrief(context.Background(), q, *owedCheck(t, h))

	// Assert
	if err != nil {
		t.Fatalf("intakeBrief = %v", err)
	}
	path := h.briefValues[len(h.briefValues)-1]["digest"]
	if path != DigestPath(LogsDir(h.stateDir), scopedKey(h), deployStarted) {
		t.Fatalf("the brief names digest %q, want the check's own", path)
	}
	written, readErr := os.ReadFile(path)
	if readErr != nil || !strings.Contains(string(written), "    1  error  daemon.merge\n") {
		t.Fatalf("the digest reads (%q, %v), want the merge site's line", written, readErr)
	}
}

func TestADigestThatCannotBeWrittenEscalatesTheCheck(t *testing.T) {
	// Arrange: the logs directory's place is taken by a file.
	h := checked(t)
	owe(t, h)
	if err := os.MkdirAll(filepath.Dir(LogsDir(h.stateDir)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(LogsDir(h.stateDir), []byte("in the way"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.logRecords = func(time.Time, time.Time) ([]LogRecord, error) {
		return []LogRecord{rec("error", "daemon.merge", "boom")}, nil
	}

	// Act
	h.o.Check(context.Background())

	// Assert
	assertBriefFailureEscalated(t, h, "the deploy check's brief could not be composed", "")
}

func TestAQuietWindowReleasesTheCheckWithoutTheLead(t *testing.T) {
	cases := []struct {
		name string
		// window is what every system logged since the last check.
		window []LogRecord
		// wantReleased is whether the check is released with no lead run.
		wantReleased bool
	}{
		{name: "a window with no warning and no error releases the check", wantReleased: true},
		{name: "a window holding one warning is the lead's", window: []LogRecord{rec("warn", "daemon.shim", "tail lag")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := checked(t)
			owe(t, h)
			h.logRecords = func(time.Time, time.Time) ([]LogRecord, error) { return tc.window, nil }

			// Act
			h.o.Check(context.Background())

			// Assert
			released := owedCheck(t, h) == nil
			quiet := len(h.recordsFor("info", opDeployCheck, "no system logged a warning or an error in the check's window; the deploy is released and the lead is not run")) == 1
			if released != tc.wantReleased || quiet != tc.wantReleased {
				t.Fatalf("released %v and recorded quiet %v, want both %v", released, quiet, tc.wantReleased)
			}
			if tc.wantReleased && len(h.queue.submissions) != 0 {
				t.Fatalf("submitted %d briefs, want the lead never told", len(h.queue.submissions))
			}
		})
	}
}

func TestAQuietReleaseRecordsWhereTheCheckReadTo(t *testing.T) {
	// Arrange
	h := checked(t)
	owe(t, h)
	h.logRecords = func(time.Time, time.Time) ([]LogRecord, error) { return nil, nil }

	// Act
	h.o.Check(context.Background())

	// Assert: the next check's window starts where this one read to.
	through, found, err := h.db.CheckedThrough(context.Background(), deployCheckKey(h))
	if err != nil || !found || through.Before(deployStarted) {
		t.Fatalf("CheckedThrough = (%v, %v, %v), want this check's read recorded", through, found, err)
	}
}

func TestACheckWindowIsItsLanding(t *testing.T) {
	cases := []struct {
		name string
		// mergeOpened is how long before the second deploy its merge began
		// running; zero for a deploy no running merge landed.
		mergeOpened time.Duration
		// ending is how the second deploy ended.
		ending deploystate.DeployEnding
		// want answers where the second check reads from, given where the
		// first read to and when the second deploy began.
		want func(firstRead, second time.Time) time.Time
	}{
		{
			name: "a landing reads from when its merge began", mergeOpened: 20 * time.Minute, ending: deploystate.DeployFinished,
			want: func(_, second time.Time) time.Time { return second.Add(-20 * time.Minute) },
		},
		{
			name: "a deploy no merge landed reads from its own start", ending: deploystate.DeployFinished,
			want: func(_, second time.Time) time.Time { return second },
		},
		{
			name: "a landing whose merge began before the last read starts where it read to", mergeOpened: 2 * time.Hour, ending: deploystate.DeployFinished,
			want: func(firstRead, _ time.Time) time.Time { return firstRead },
		},
		{
			name: "a crash reads from where the last check read to", mergeOpened: 20 * time.Minute, ending: deploystate.DaemonCrashed,
			want: func(firstRead, _ time.Time) time.Time { return firstRead },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a first check read through its clock, and a second
			// deploy began an hour later.
			h := checked(t)
			owe(t, h)
			h.logRecords = func(time.Time, time.Time) ([]LogRecord, error) { return nil, nil }
			h.o.Check(context.Background())
			firstRead, _, err := h.db.CheckedThrough(context.Background(), deployCheckKey(h))
			if err != nil {
				t.Fatal(err)
			}
			second := deployStarted.Add(time.Hour)
			if tc.mergeOpened != 0 {
				h.runningMergeOpenedAt(t, second.Add(-tc.mergeOpened))
			}
			h.now = second.Add(time.Minute)
			oweAt(t, h, second)
			if err := h.o.NoteDeployEnding(context.Background(), second, tc.ending); err != nil {
				t.Fatal(err)
			}
			var reads []time.Time
			h.logRecords = func(from, _ time.Time) ([]LogRecord, error) { reads = append(reads, from); return nil, nil }

			// Act
			h.o.Check(context.Background())

			// Assert
			want := tc.want(firstRead, second)
			if len(reads) == 0 || !reads[0].Equal(want) {
				t.Fatalf("the second check read from %v, want %v", reads, want)
			}
		})
	}
}

func TestACheckFileIsItsRepositorysOwnAndOneOfTheQueuesLogs(t *testing.T) {
	tests := []struct {
		name string
		path func(dir string, repo mergestate.RepoKey, at time.Time) string
		// before is the file's name before it named its repository, which the
		// retention pass still prunes.
		before string
	}{
		{name: "a deploy check's digest", path: DigestPath, before: "deploy_check-1795121928.log"},
		{name: "a production check's site file", path: ProductionSitePath, before: "production_check-1795121928.log"},
		{name: "a production run's site file", path: ProductionRunSitePath, before: "production_run-1795121928.log"},
	}
	seen := map[string]string{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			at := time.Unix(1795121928, 0)

			// Act
			one, other := tt.path("/state/merge-logs", "/a/.git", at), tt.path("/state/merge-logs", "/b/.git", at)

			// Assert
			if one == other || seen[one] != "" {
				t.Fatalf("one second's files are %s and %s (also %q's), want each its own", one, other, seen[one])
			}
			seen[one] = tt.name
			if filepath.Dir(one) != "/state/merge-logs" || !IsLog(filepath.Base(one)) || !IsLog(tt.before) {
				t.Fatalf("%s or %s is no queue log, want both pruned with the rest", one, tt.before)
			}
		})
	}
}

func TestLeaveOutDropsTheRecordsOfEveryKnownKind(t *testing.T) {
	kinds := []deploystate.IgnoredRecordKind{
		{Operation: "daemon.ghclient.post", MessageContains: "Parent comment not found", Why: "GitHub's own"},
		{Operation: "elisp.spell", Why: "user-driven"},
	}
	cases := []struct {
		name     string
		record   LogRecord
		wantKept bool
	}{
		{name: "a record of a kind's operation holding its text is left out", record: rec("error", "daemon.ghclient.post", "404 Parent comment not found")},
		{name: "a record of that operation without the text is kept", record: rec("error", "daemon.ghclient.post", "500 server error"), wantKept: true},
		{name: "every record of an operation named with no text is left out", record: rec("error", "elisp.spell", "anything at all")},
		{name: "a record of another operation holding the text is kept", record: rec("error", "daemon.merge", "Parent comment not found"), wantKept: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			kept, left := leaveOut([]LogRecord{tc.record}, kinds)

			// Assert
			if (len(kept) == 1) != tc.wantKept || (len(left) == 1) == tc.wantKept {
				t.Fatalf("leaveOut kept %d and left out %v, want kept %v", len(kept), left, tc.wantKept)
			}
		})
	}
}

func TestLeaveOutCountsWhatEachKindDropped(t *testing.T) {
	// Arrange
	kinds := []deploystate.IgnoredRecordKind{{Operation: "elisp.spell", Why: "user-driven"}, {Operation: "never.logged", Why: "unused"}}
	records := []LogRecord{rec("error", "elisp.spell", "a"), rec("error", "elisp.spell", "b"), rec("warn", "daemon.merge", "c")}

	// Act
	kept, left := leaveOut(records, kinds)

	// Assert: one entry, for the kind that matched, with its count.
	if len(kept) != 1 || len(left) != 1 || left[0].Kind.Operation != "elisp.spell" || left[0].Count != 2 {
		t.Fatalf("leaveOut kept %d and left out %+v, want one kept and two spell records left out", len(kept), left)
	}
}

func TestAWindowHoldingOnlyIgnoredKindsReleasesTheCheckWithoutTheLead(t *testing.T) {
	// Arrange: the window's only record is of a kind the checks leave out.
	h := checked(t)
	owe(t, h)
	if err := h.db.IgnoreRecordKind(context.Background(), deploystate.IgnoredRecordKind{Operation: "daemon.shim", Why: "passes on its own", AddedAt: deployStarted}); err != nil {
		t.Fatal(err)
	}
	h.logRecords = func(time.Time, time.Time) ([]LogRecord, error) {
		return []LogRecord{rec("warn", "daemon.shim", "tail lag")}, nil
	}

	// Act
	h.o.Check(context.Background())

	// Assert
	if owedCheck(t, h) != nil || len(h.queue.submissions) != 0 {
		t.Fatalf("submitted %d briefs with the check still owed %v; want it released and the lead never told", len(h.queue.submissions), owedCheck(t, h) != nil)
	}
}

func TestOnlyALeadChangesTheIgnoredRecords(t *testing.T) {
	kind := deploystate.IgnoredRecordKind{Operation: "daemon.shim", MessageContains: "tail lag", Why: "passes on its own"}
	cases := []struct {
		name string
		// lead is whether the asking workspace is the queue's lead,
		// and production whether it is its repository lead.
		lead, production bool
		// change runs one change as workspace ws-fixer.
		change   func(h *harness) error
		wantKept int
	}{
		{name: "the lead records a kind", lead: true, wantKept: 1,
			change: func(h *harness) error { return h.o.IgnoreRecords(context.Background(), "ws-fixer", kind) }},
		{name: "the lead withdraws a kind", lead: true,
			change: func(h *harness) error {
				if err := h.o.IgnoreRecords(context.Background(), "ws-fixer", kind); err != nil {
					return err
				}
				return h.o.UnignoreRecords(context.Background(), "ws-fixer", kind.Operation, kind.MessageContains)
			}},
		{name: "the repository lead records a kind", lead: true, production: true, wantKept: 1,
			change: func(h *harness) error { return h.o.IgnoreRecords(context.Background(), "ws-prod", kind) }},
		{name: "a workspace that is no lead is refused, and nothing is recorded",
			change: func(h *harness) error { return h.o.IgnoreRecords(context.Background(), "ws-fixer", kind) }},
		{name: "a workspace that is no lead cannot withdraw one",
			change: func(h *harness) error {
				return h.o.UnignoreRecords(context.Background(), "ws-fixer", kind.Operation, kind.MessageContains)
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := checked(t)
			switch {
			case tc.production:
				h.db.recordRepositoryLead(theRepository, "ws-prod")
			case tc.lead:
				owe(t, h)
				withLead(t, h)
			}
			seeded, err := h.db.IgnoredRecordKinds(context.Background())
			if err != nil {
				t.Fatal(err)
			}

			// Act
			err = tc.change(h)

			// Assert
			var refused *RefusalError
			if tc.lead == errors.As(err, &refused) || (tc.lead && err != nil) {
				t.Fatalf("the change = %v, want refused %v", err, !tc.lead)
			}
			if !tc.lead && refused.Arm != ArmNotMergeQueueLead {
				t.Fatalf("refused as %s, want %s", refused.Arm, ArmNotMergeQueueLead)
			}
			kinds, readErr := h.db.IgnoredRecordKinds(context.Background())
			if readErr != nil || len(kinds)-len(seeded) != tc.wantKept {
				t.Fatalf("kinds went from %d to %d (%v), want %d more", len(seeded), len(kinds), readErr, tc.wantKept)
			}
		})
	}
}
