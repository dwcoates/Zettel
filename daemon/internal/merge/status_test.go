package merge

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/rowvalues"
	"zettel/daemon/internal/state/workspacestate"
)

// statusHarness is a harness whose registered repository keys the queue its
// workspaces' merges are in, with one async merge running and one own-branch
// merge waiting at the front.
func statusHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.keyRegisteredRepo()
	h.registerOther(otherWorkspace, "ws-two", "agent/two")
	h.db.mu.Lock()
	h.db.queues[h.repoKey()] = []mergestate.MergeQueueEntry{
		{Repo: h.repoKey(), Workspace: theWorkspace, State: mergestate.MergeAdmitted, Source: mergestate.MergeSource{Kind: mergestate.MergeSourceOwnBranch, Branch: "agent/one"}},
		{Repo: h.repoKey(), Workspace: otherWorkspace, State: mergestate.MergeQueued, Source: mergestate.MergeSource{Kind: mergestate.MergeSourceOwnBranch, Branch: "agent/two", Front: true}},
	}
	h.db.mu.Unlock()
	holdMerges(h, theWorkspace, otherWorkspace)
	h.o.events.mu.Lock()
	h.o.events.steps[theWorkspace] = mergefacts.StepTesting
	h.o.events.mu.Unlock()
	return h
}

func TestStatusAnswersEachQueueWithItsMembersAndSteps(t *testing.T) {
	tests := []struct {
		name  string
		scope *RepositoryScope
	}{
		{name: "every registered repository"},
		{name: "the one repository a scope names", scope: &RepositoryScope{ID: theRepository}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := statusHarness(t)

			// Act
			got, err := h.o.Status(context.Background(), tt.scope)

			// Assert
			if err != nil {
				t.Fatalf("Status: %v", err)
			}
			if len(got) != 1 || got[0].Repository.ID != theRepository || got[0].Queue.Repo != h.repoKey() {
				t.Fatalf("Status = %+v, want the one registered repository's queue", got)
			}
			members := got[0].Queue.Members
			want := []QueueMember{
				{Workspace: theWorkspace, Name: members[0].Name, Branch: "agent/one", Mode: MergeModeOneShot, Started: true, Step: mergefacts.StepTesting},
				{Workspace: otherWorkspace, Name: members[1].Name, Branch: "agent/two", Mode: members[1].Mode, Front: true},
			}
			if !reflect.DeepEqual(members, want) {
				t.Errorf("members = %+v, want %+v", members, want)
			}
		})
	}
}

func TestStatusSaysWhichWorkspaceAWaitingMergeWaitsFor(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *harness)
		want    *WaitElsewhere
	}{
		{name: "its own, which another daemon serves", arrange: func(h *harness) { h.standing.serve(otherWorkspace, false) },
			want: &WaitElsewhere{Workspace: otherWorkspace, Name: "ws-two", Daemon: olderDaemon}},
		{name: "the one its landing closes", arrange: func(h *harness) {
			closesOnLanding(h, otherWorkspace)
			h.standing.serve(closedByLanding, false)
		}, want: &WaitElsewhere{Workspace: closedByLanding, Name: "closed-one", Daemon: olderDaemon}},
		{name: "none for a merge already admitted", arrange: func(h *harness) { h.standing.serve(theWorkspace, false) }},
		{name: "none for one this daemon itself holds", arrange: func(h *harness) {
			h.o.mu.Lock()
			defer h.o.mu.Unlock()
			h.o.takenAway[otherWorkspace] = suspendRestart
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := statusHarness(t)
			tt.arrange(h)

			// Act
			got, err := h.o.Status(context.Background(), nil)

			// Assert
			if err != nil || len(got) != 1 {
				t.Fatalf("Status = %+v, %v; want the one queue", got, err)
			}
			members := got[0].Queue.Members
			if members[0].Elsewhere != nil || !reflect.DeepEqual(members[1].Elsewhere, tt.want) {
				t.Fatalf("waits = %+v, %+v; want none for the admitted merge and %+v for the waiting one", members[0].Elsewhere, members[1].Elsewhere, tt.want)
			}
		})
	}
}

func TestStatusAnswersThoughTheWorkspaceAMergeWaitsForHasNoRecord(t *testing.T) {
	// Arrange: the workspace the landing closes was purged.
	h := statusHarness(t)
	setRecord(h, otherWorkspace, func(record *workspacestate.Workspace) {
		record.Effects = &rowvalues.LandingEffects{CloseAfter: "ws-gone"}
	})
	h.standing.serve("ws-gone", false)

	// Act
	got, err := h.o.Status(context.Background(), nil)

	// Assert
	if err != nil || len(got) != 1 {
		t.Fatalf("Status = %+v, %v; want the one queue", got, err)
	}
	want := &WaitElsewhere{Workspace: "ws-gone", Daemon: olderDaemon}
	if wait := got[0].Queue.Members[1].Elsewhere; !reflect.DeepEqual(wait, want) {
		t.Fatalf("waits = %+v, want %+v", wait, want)
	}
}

func TestStatusRefusesAnUnknownRepository(t *testing.T) {
	// Arrange
	h := statusHarness(t)

	// Act
	_, err := h.o.Status(context.Background(), &RepositoryScope{ID: "repo-9"})

	// Assert
	if refusal, ok := Refused(err); !ok || refusal.Arm != ArmUnknownRepository {
		t.Fatalf("Status = %v, want the unknown_repository refusal", err)
	}
	if !loggedLike(h, logLike{op: "daemon.merge.status", text: "refused a merge queue status for a repository the registry does not hold"}) {
		t.Errorf("no record of the refusal: %+v", h.logs.Records())
	}
}

func TestStatusPassesOverAnUnresolvableRegistrationAndAnswersTheRest(t *testing.T) {
	// Arrange
	h := statusHarness(t)
	h.registerRepo("repo-gone", "/gone/checkout")
	h.git.mu.Lock()
	h.git.commonDirErrs = map[string]error{"/gone/checkout": errors.New("not a git repository")}
	h.git.mu.Unlock()

	// Act
	got, err := h.o.Status(context.Background(), nil)

	// Assert
	if err != nil {
		t.Fatalf("Status: %v, want the readable queues answered", err)
	}
	if len(got) != 1 || got[0].Repository.ID != theRepository {
		t.Fatalf("Status = %+v, want only the readable repository's queue", got)
	}
	if !loggedLike(h, logLike{level: "warn", op: "daemon.merge.status", text: "could not resolve a registered repository's queue; it is passed over"}) {
		t.Errorf("no record of the passed-over repository: %+v", h.logs.Records())
	}
}

func TestStatusFailsHardWhenTheScopedRepositorysKeyCannotBeRead(t *testing.T) {
	// Arrange
	h := statusHarness(t)
	h.git.mu.Lock()
	h.git.commonDirErr = errors.New("git gone")
	h.git.mu.Unlock()

	// Act
	_, err := h.o.Status(context.Background(), &RepositoryScope{ID: theRepository})

	// Assert
	if _, refused := Refused(err); err == nil || refused {
		t.Fatalf("Status = %v, want a hard failure", err)
	}
	if !loggedLike(h, logLike{level: "error", op: "daemon.merge.status", text: "could not resolve the scoped repository's queue key"}) {
		t.Errorf("no error record: %+v", h.logs.Records())
	}
}

func TestStatusFailsHardWhenTheRegistryCannotBeRead(t *testing.T) {
	// Arrange
	h := statusHarness(t)
	h.db.mu.Lock()
	h.db.reposErr = errors.New("database locked")
	h.db.mu.Unlock()

	// Act
	_, err := h.o.Status(context.Background(), nil)

	// Assert
	if err == nil {
		t.Fatal("Status answered without the registry")
	}
	if !loggedLike(h, logLike{level: "error", op: "daemon.merge.status", text: "could not read the repository registry"}) {
		t.Errorf("no error record: %+v", h.logs.Records())
	}
}

func TestStatusAnswersAMergeBackInLineFromItsRepairAsWaiting(t *testing.T) {
	tests := []struct {
		name        string
		backInLine  bool
		wantStarted bool
	}{
		{name: "an admitted merge being worked on is started", wantStarted: true},
		{name: "an admitted merge back in line from its repair waits", backInLine: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the head is admitted with a progress record.
			h := statusHarness(t)
			doc := progressDoc{Version: progressVersion, Repo: string(h.repoKey()), Step: TabTests,
				Subject: subjectDoc{TargetDir: h.repoRoot}, Active: roundDoc{Kind: TabTests, N: 1}, BackInLine: tt.backInLine}
			encoded, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			h.db.mu.Lock()
			h.db.progress[theWorkspace] = mergestate.MergeProgress{Workspace: theWorkspace, Document: encoded}
			h.db.mu.Unlock()

			// Act
			got, err := h.o.Status(context.Background(), nil)

			// Assert
			if err != nil || len(got) != 1 {
				t.Fatalf("Status = %+v, %v", got, err)
			}
			if head := got[0].Queue.Members[0]; head.Started != tt.wantStarted || (head.Step != "") != tt.wantStarted {
				t.Fatalf("head = %+v, want started %v with a step only when started", head, tt.wantStarted)
			}
		})
	}
}

func TestStatusAnswersWhatTheQueueDoesToAnEnteringContext(t *testing.T) {
	// Arrange
	h := statusHarness(t)
	h.db.contextOff = mergestate.QueueContextOptimization{ModelSwitch: true}

	// Act
	got, err := h.o.Status(context.Background(), nil)

	// Assert
	if want := (mergestate.QueueContextOptimization{Compaction: true}); err != nil || len(got) != 1 || got[0].ContextOptimization != want {
		t.Fatalf("Status = %+v, %v; want the context optimization %+v", got, err, want)
	}
}

func TestStatusFailsHardWhenTheContextOptimizationCannotBeRead(t *testing.T) {
	// Arrange
	h := statusHarness(t)
	h.db.contextErr = errors.New("disk I/O error")

	// Act
	_, err := h.o.Status(context.Background(), nil)

	// Assert
	if err == nil || len(h.recordsFor("error", "daemon.merge.status", "could not read what a repository's queue does to the context of a workspace entering it")) != 1 {
		t.Fatalf("Status = %v with records %v, want the failure answered and recorded once", err, h.logs.Records())
	}
}
