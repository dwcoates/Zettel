package workspace

import (
	"context"
	"errors"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
)

// mergeQueueLead registers the workspace leading the merge queue of the repository at
// REPO, which every mediator is a child of.
func mergeQueueLead(t *testing.T, f *fixture, repo string) workspacestate.Workspace {
	t.Helper()
	lead := f.workspaceInRepo(t, "lead", repo)
	lead.Leads = workspacestate.SpaceMergeQueue
	f.db.workspaces[lead.ID] = lead
	return lead
}

func TestABatchMediatorIsAnUnpromptedQuietChildOfTheLead(t *testing.T) {
	// Act
	spec := batchMediatorSpec("/repo", "lead", "lisp-fixes", "fable")

	// Assert
	if spec.RepoDir != "/repo" || spec.Name != "lisp-fixes" || spec.Model != "fable" || spec.InitialPrompt != "" || spec.OneShot {
		t.Fatalf("spec = %+v, want an unprompted workspace on fable that never lands itself", spec)
	}
	if !spec.batchMediator {
		t.Fatalf("spec = %+v, want the queue's own create, which its lead's space admits", spec)
	}
	if spec.Parent == nil || *spec.Parent != "lead" || spec.Requester != nil || spec.Landing == nil {
		t.Fatalf("spec = %+v, want the lead's child, landing on the main branch, that nobody asked to follow", spec)
	}
}

func TestCreateBatchMediatorPicksTheLeadsEffort(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": catalogOf("opus", "sonnet")}
	repo := mainWorktree(t, f)
	lead := mergeQueueLead(t, f, repo)

	// Act
	made, err := f.verbs.(*verbs).CreateBatchMediator(context.Background(), repo, lead.ID, "lisp-fixes", nil)

	// Assert
	if err != nil {
		t.Fatalf("CreateBatchMediator: %v", err)
	}
	if made.Name != "lisp-fixes" || made.Parent == nil || *made.Parent != lead.ID {
		t.Fatalf("made %+v, want the lead's child under its name", made)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "info", Operation: opBatchMediators, Message: "made a batch's mediator"}); !ok {
		t.Fatalf("records = %+v, want the made mediator recorded", f.log.logger.Records())
	}
}

func TestABatchMediatorThatCannotBeMadeIsRecorded(t *testing.T) {
	tests := []struct {
		name string
		// repo answers the repository, with the workspace "lead" in it.
		repo    func(t *testing.T, f *fixture) string
		as      string
		level   string
		message string
		named   bool
	}{
		{name: "a name that is no workspace's", repo: func(t *testing.T, f *fixture) string {
			dir := mainWorktree(t, f)
			mergeQueueLead(t, f, dir)
			return dir
		}, as: "no such name!", level: "info",
			message: "a batch's mediator cannot have the name chosen for it", named: true},
		{name: "no repository to make it in", repo: func(t *testing.T, _ *fixture) string { return t.TempDir() + "/none" }, as: "lisp-fixes",
			level: "error", message: "a batch's mediator could not be made"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			repo := tt.repo(t, f)
			f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": catalogOf("opus", "sonnet")}

			// Act
			_, err := f.verbs.(*verbs).CreateBatchMediator(context.Background(), repo, "lead", tt.as, nil)

			// Assert
			if err == nil || IsNameRefusal(err) != tt.named {
				t.Fatalf("CreateBatchMediator = %v, want a refused name: %v", err, tt.named)
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: tt.level, Operation: opBatchMediators, Message: tt.message}); !ok {
				t.Fatalf("records = %+v, want %q", f.log.logger.Records(), tt.message)
			}
		})
	}
}

func TestCloseBatchMediator(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(f *fixture, ws ids.WorkspaceID)
		closed  bool
	}{
		{name: "a quiet one closes as delivered", arrange: func(*fixture, ids.WorkspaceID) {}, closed: true},
		{name: "a running turn is left to end", arrange: func(f *fixture, _ ids.WorkspaceID) { runningTurn(f, 0) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			ws := f.workspace("w1", t.TempDir()).ID
			tt.arrange(f, ws)

			// Act
			err := f.verbs.(*verbs).CloseBatchMediator(context.Background(), ws)

			// Assert
			if tt.closed != (err == nil) || !tt.closed && !IsFinishRefusal(err) {
				t.Fatalf("CloseBatchMediator = %v, want closed: %v", err, tt.closed)
			}
		})
	}
}

func TestIsNameRefusal(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nothing"},
		{name: "a failure", err: errors.New("the disk is full")},
		{name: "another refusal", err: &Refusal{Arm: ArmUncommittedChanges}},
		{name: "an invalid name", err: &Refusal{Arm: ArmInvalidName}, want: true},
		{name: "a name another create claims", err: &Refusal{Arm: ArmNameReserved}, want: true},
		{name: "a name a workspace holds", err: &Refusal{Arm: ArmNameHeld}, want: true},
		{name: "a name a branch has", err: &Refusal{Arm: ArmNameBranchExists}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := IsNameRefusal(tt.err)

			// Assert
			if got != tt.want {
				t.Fatalf("IsNameRefusal = %v, want %v", got, tt.want)
			}
		})
	}
}
