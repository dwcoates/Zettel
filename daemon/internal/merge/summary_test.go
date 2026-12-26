package merge

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
)

// summaryOf reads the one queue's summary facts, failing the test on an error.
func summaryOf(t *testing.T, h *harness) SummaryFacts {
	t.Helper()
	got, err := h.o.Summary(context.Background(), nil)
	if err != nil || len(got) != 1 {
		t.Fatalf("Summary = %+v, %v; want one queue's facts", got, err)
	}
	return got[0]
}

// setEntry changes the stored queue entry of WS with CHANGE.
func setEntry(h *harness, ws ids.WorkspaceID, change func(*mergestate.MergeQueueEntry)) {
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	queue := h.db.queues[h.repoKey()]
	for i := range queue {
		if queue[i].Workspace == ws {
			change(&queue[i])
		}
	}
}

// running records the active merge's progress, DOC's facts changed by CHANGE,
// as its admission leaves it: its branch landing in the main checkout.
func running(t *testing.T, h *harness, change func(*progressDoc)) {
	t.Helper()
	doc := progressDoc{Version: progressVersion, Repo: string(h.repoKey()), Step: TabTests,
		Subject: subjectDoc{Branch: "agent/one", TargetDir: h.repoRoot}, Active: roundDoc{Kind: TabTests, N: 1}}
	if change != nil {
		change(&doc)
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	h.db.progress[theWorkspace] = mergestate.MergeProgress{Workspace: theWorkspace, Document: encoded}
}

// versionedStatus is statusHarness in a versioned repository whose active
// merge is running and whose branch changes CHANGED.
func versionedStatus(t *testing.T, changed ...string) *harness {
	t.Helper()
	h := statusHarness(t)
	h.emacsRepo()
	running(t, h, nil)
	h.git.mu.Lock()
	defer h.git.mu.Unlock()
	h.git.tagsMerged = []string{"1.2.3", "1.10.0", "not-a-version"}
	h.git.changedIn = map[string][][]string{"master...agent/one": {changed}}
	return h
}

func TestSummaryTellsEachMergeWithItsMarks(t *testing.T) {
	// Arrange
	h := versionedStatus(t, "proto/src/a.proto")
	at := time.Unix(1_700_000_000, 0)
	setEntry(h, theWorkspace, func(e *mergestate.MergeQueueEntry) {
		e.Clock = mergestate.MergeClock{Phase: mergestate.MergeClockActive, Since: at}
		e.Source.Version = &mergestate.VersionIncrement{ChangelogLine: "x"}
	})
	setEntry(h, otherWorkspace, func(e *mergestate.MergeQueueEntry) {
		e.ColdGated, e.WaitsOn, e.WaitsOnName, e.EnqueuedAt = true, theWorkspace, "ws-one", at
	})
	// Act
	got := summaryOf(t, h)

	// Assert
	if len(got.Entries) != 2 || got.Entries[0].Out || got.Entries[1].Out {
		t.Fatalf("entries = %+v; want the two merges in line", got.Entries)
	}
	head, waiting := got.Entries[0], got.Entries[1]
	if !head.ActiveSince.Equal(at) || head.Version == nil || head.Version.ChangelogLine != "x" {
		t.Fatalf("head = %+v; want its active stretch and its version increment", head)
	}
	if !waiting.ColdGated || waiting.WaitsOnName != "ws-one" || !waiting.EnqueuedAt.Equal(at) || !waiting.Member.Front || !waiting.ActiveSince.IsZero() {
		t.Fatalf("waiting = %+v; want front, cold gated, placed behind ws-one, enqueued at %s", waiting, at)
	}
	if got.Active == nil || got.Active.Member.Workspace != theWorkspace || got.Active.Member.Step != mergefacts.StepTesting {
		t.Fatalf("active = %+v; want the running head at its step", got.Active)
	}
	if got.Active.NextVersion != "1.11.0" || got.Active.VersionErr != nil {
		t.Fatalf("next version = %q (%v); want the highest tag's next minor", got.Active.NextVersion, got.Active.VersionErr)
	}
}

func TestSummaryLeavesAMergeWhoseAheadLandedUnmarkedAsWaitingBehind(t *testing.T) {
	// Arrange
	h := statusHarness(t)
	setEntry(h, otherWorkspace, func(e *mergestate.MergeQueueEntry) {
		e.WaitsOn, e.WaitsOnName, e.WaitsOnLeft = theWorkspace, "ws-one", mergestate.MergeLeftLanded
	})

	// Act
	got := summaryOf(t, h)

	// Assert
	if got.Entries[1].WaitsOnName != "" {
		t.Fatalf("entry = %+v; a merge whose ahead landed waits behind nothing", got.Entries[1])
	}
}

func TestSummaryTellsTheRepairsOfTheActiveMerge(t *testing.T) {
	// Arrange
	h := statusHarness(t)
	doc := progressDoc{Version: progressVersion, Repo: string(h.repoKey()), Step: TabTests, Subject: subjectDoc{TargetDir: h.repoRoot},
		Active: roundDoc{Kind: TabTests, N: 1}, FixAttempt: 2, FailingSuites: []string{"daemon"}, ConflictAttempts: 1, ConflictFiles: []string{"a.go"}}
	encoded, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	h.db.mu.Lock()
	h.db.progress[theWorkspace] = mergestate.MergeProgress{Workspace: theWorkspace, Document: encoded}
	h.db.mu.Unlock()

	// Act
	got := summaryOf(t, h)

	// Assert
	a := got.Active
	if a == nil || a.FixAttempts != 2 || len(a.FailingSuites) != 1 || a.FailingSuites[0] != "daemon" || a.ConflictAttempts != 1 || a.ConflictFiles[0] != "a.go" {
		t.Fatalf("active = %+v; want its two fixing rounds, one conflict round and what they were for", a)
	}
}

func TestSummaryForecastsTheVersionTheLandingWillTag(t *testing.T) {
	tests := []struct {
		name    string
		said    *mergestate.VersionIncrement
		changed []string
		want    string
	}{
		{name: "a proto changed", changed: []string{"proto/src/a.proto"}, want: "0.5.0"},
		{name: "no proto", changed: []string{"daemon/x.go"}, want: "0.4.8"},
		{name: "a major asked for", said: aMajor(), changed: []string{"daemon/x.go"}, want: "1.0.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: one merge forecast, and the same changes landed.
			queued := versionedStatus(t, tt.changed...)
			queued.git.mu.Lock()
			queued.git.tagsMerged = []string{"0.4.7"}
			queued.git.mu.Unlock()
			setEntry(queued, theWorkspace, func(e *mergestate.MergeQueueEntry) { e.Source.Version = tt.said })
			landing := newHarness(t)
			landing.git.tagsMerged = []string{"0.4.7"}
			landing.landingChanges(tt.changed...)
			said := tt.said
			if said == nil {
				said = aSaidLine()
			}

			// Act
			forecast := summaryOf(t, queued).Active
			err := landWithVersion(t, landing, said)

			// Assert
			if err != nil || forecast == nil || forecast.NextVersion != tt.want {
				t.Fatalf("forecast %+v, landing %v; want %s forecast", forecast, err, tt.want)
			}
			if want := tt.want + "@" + theMergeCommit + ": " + said.ChangelogLine; len(landing.git.createdTags) != 1 || landing.git.createdTags[0] != want {
				t.Fatalf("tags created = %q, want the forecast %q", landing.git.createdTags, want)
			}
		})
	}
}

func TestSummaryTellsNoVersionForAMergeThatIsTaggedNone(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T) *harness
	}{
		{name: "an unversioned repository", arrange: func(t *testing.T) *harness {
			h := statusHarness(t)
			running(t, h, nil)
			return h
		}},
		{name: "a child landing into its parent's worktree", arrange: func(t *testing.T) *harness {
			h := versionedStatus(t)
			running(t, h, func(d *progressDoc) { d.Subject.TargetDir = t.TempDir() })
			return h
		}},
		{name: "a merge that has landed already", arrange: func(t *testing.T) *harness {
			h := versionedStatus(t)
			running(t, h, func(d *progressDoc) { d.Outcome = &outcomeDoc{Landed: "abc", Target: "master"} })
			return h
		}},
		{name: "a merge with no record yet", arrange: statusHarness},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := tt.arrange(t)

			// Act
			got := summaryOf(t, h)

			// Assert
			if got.Active == nil || got.Active.NextVersion != "" || got.Active.VersionErr != nil {
				t.Fatalf("active = %+v; want no version and no error", got.Active)
			}
			h.git.mu.Lock()
			defer h.git.mu.Unlock()
			if slices.Contains(h.git.calls, "tags_merged") {
				t.Fatalf("git calls = %v; the repository's tags were read for a merge that is tagged none", h.git.calls)
			}
		})
	}
}

func TestSummaryTellsAVersionThatCouldNotBeReadAndLogsIt(t *testing.T) {
	tests := []struct {
		name    string
		tags    []string
		tagsErr error
		diffErr error
	}{
		{name: "the tags cannot be read", tagsErr: errors.New("git is gone")},
		{name: "no version tag is reachable", tags: []string{"nightly"}},
		{name: "what the branch changes cannot be read", tags: []string{"0.4.7"}, diffErr: errors.New("git is gone")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := versionedStatus(t)
			h.git.mu.Lock()
			h.git.tagsMerged, h.git.tagsMergedErr = tc.tags, tc.tagsErr
			h.git.changedIn, h.git.changedErr = nil, tc.diffErr
			h.git.mu.Unlock()

			// Act
			got := summaryOf(t, h)

			// Assert
			if got.Active == nil || got.Active.NextVersion != "" || got.Active.VersionErr == nil {
				t.Fatalf("active = %+v; want a version error and no version", got.Active)
			}
			record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.merge.summary_active"})
			if !ok {
				t.Fatalf("records = %v; want the canonical ERROR record", h.logs.Records())
			}
			for _, field := range []string{"repository", dlog.KeyWorkspaceID, "dir", "branch"} {
				if _, has := record.Context[field]; !has {
					t.Fatalf("record context = %+v; want %q", record.Context, field)
				}
			}
		})
	}
}

func TestSummaryCarriesThePauseAndTheDeployHold(t *testing.T) {
	// Arrange
	h := statusHarness(t)
	since := time.Unix(1_700_000_000, 0)
	h.db.mu.Lock()
	h.db.paused[h.repoKey()] = true
	h.db.pauses[h.repoKey()] = &mergestate.MergeQueuePause{At: since, By: mergestate.MergeQueuePauser{Kind: mergestate.MergeQueuePauserWorkspace, Name: "ws-two"}, Hard: true}
	h.db.deployHold = deploystate.DeployHold{Held: true, Since: since, Skipped: 3}
	h.db.mu.Unlock()

	// Act
	got := summaryOf(t, h)

	// Assert
	if got.Pause == nil || got.Pause.By.Name != "ws-two" || !got.Pause.Hard || !got.DeployHold.Held || got.DeployHold.Skipped != 3 {
		t.Fatalf("facts = pause %+v, hold %+v; want the standing pause and hold", got.Pause, got.DeployHold)
	}
}

func TestSummaryOfAnUnpausedQueueHasNoPause(t *testing.T) {
	// Act
	got := summaryOf(t, statusHarness(t))

	// Assert
	if got.Pause != nil || got.DeployHold.Held {
		t.Fatalf("facts = pause %+v, hold %+v; want neither", got.Pause, got.DeployHold)
	}
}

func TestSummaryOfAnEmptyQueue(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.keyRegisteredRepo()

	// Act
	got := summaryOf(t, h)

	// Assert
	if len(got.Entries) != 0 || got.Active != nil {
		t.Fatalf("facts = %+v; want no merge", got)
	}
}

func TestSummaryRefusesAnUnknownRepositoryAsStatusDoes(t *testing.T) {
	// Arrange
	h := statusHarness(t)

	// Act
	_, err := h.o.Summary(context.Background(), &RepositoryScope{ID: "no-such-repo"})

	// Assert
	if refusal, ok := Refused(err); !ok || refusal.Arm != ArmUnknownRepository {
		t.Fatalf("error = %v; want the unknown_repository refusal", err)
	}
}

func TestSummaryFailsHardAndLogsWhenTheDeployHoldCannotBeRead(t *testing.T) {
	// Arrange
	h := statusHarness(t)
	h.db.mu.Lock()
	h.db.deployHoldErr = errors.New("database is locked")
	h.db.mu.Unlock()

	// Act
	_, err := h.o.Summary(context.Background(), nil)

	// Assert
	if err == nil {
		t.Fatal("Summary answered no error for an unreadable deploy hold")
	}
	record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.merge.summary",
		Message: "could not read the facts of a repository's merge queue summary"})
	if !ok || record.Context["repository"] != string(theRepository) {
		t.Fatalf("records = %v; want the failure at ERROR naming the repository", h.logs.Records())
	}
}

func TestSummaryFailsWhenTheQueueCannotBeRead(t *testing.T) {
	// Arrange
	h := statusHarness(t)
	h.db.mu.Lock()
	h.db.queueReadErr = errors.New("database is locked")
	h.db.mu.Unlock()

	// Act
	_, err := h.o.Summary(context.Background(), nil)

	// Assert
	if err == nil {
		t.Fatal("Summary answered no error for an unreadable queue")
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.merge.status"}); !ok {
		t.Fatalf("records = %v; want the status read's ERROR record", h.logs.Records())
	}
}
