package server

import (
	"context"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect"

	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/ids"
)

// selectedIn is ROSTER with workspace ID selected.
func selectedIn(id string, roster *frontendv1.WorkspaceRoster) *frontendv1.WorkspaceRoster {
	roster.Current = &frontendv1.RosterCurrentWorkspace{Workspace: &workspacev1.WorkspaceRef{Id: id}}
	return roster
}

// namesPush is a push whose open workspaces are NAMES, with SELECTED selected.
func namesPush(selected string, names ...string) *frontendv1.RosterPush {
	var rows []*frontendv1.RosterOpenRow
	for _, name := range names {
		rows = append(rows, mentionRow("id-"+name, name))
	}
	return openOnly(selectedIn(selected, mentionRoster(rows))).push
}

// hostMentionsOf is viewer "v"'s host mentions beside SELECTS, counting in
// RESOLVED each roster it resolved.
func hostMentionsOf(selects *unansweredSelects, resolved *int) *hostMentions {
	return &hostMentions{selects: selects, tracker: &mentionTargetsTracker{
		viewer: "v",
		now:    func() time.Time { *resolved++; return mentionNow },
		mergedRows: func() ([]*frontendv1.RosterRow, *frontendv1.RosterPush, bool) {
			return nil, &frontendv1.RosterPush{}, true
		},
	}}
}

// TestHostMentionsSendsASetOnlyToTheSelectedWorkspace walks the rosters one
// host stream of workspace v is offered, and what it is sent for each.
func TestHostMentionsSendsASetOnlyToTheSelectedWorkspace(t *testing.T) {
	type step struct {
		push *frontendv1.RosterPush
		want []string // nil for nothing sent
	}
	tests := []struct {
		name         string
		steps        []step
		wantResolved int
	}{
		{name: "the first set goes to a workspace that is not selected", wantResolved: 1,
			steps: []step{{namesPush("other", "a"), []string{"a=id-a"}}}},
		{name: "a changed set goes to the selected workspace", wantResolved: 2,
			steps: []step{{namesPush("v", "a"), []string{"a=id-a"}}, {namesPush("v", "a", "b"), []string{"a=id-a", "b=id-b"}}}},
		{name: "a changed set is held, unresolved, from a workspace that is not selected", wantResolved: 1,
			steps: []step{{namesPush("other", "a"), []string{"a=id-a"}}, {namesPush("other", "a", "b"), nil}}},
		{name: "selecting the workspace sends the set in force", wantResolved: 2,
			steps: []step{
				{namesPush("other", "a"), []string{"a=id-a"}}, {namesPush("other", "a", "b"), nil},
				{namesPush("other", "a", "b", "c"), nil}, {namesPush("v", "a", "b", "c"), []string{"a=id-a", "b=id-b", "c=id-c"}},
			}},
		{name: "switching back and forth resends nothing", wantResolved: 3,
			steps: []step{
				{namesPush("v", "a"), []string{"a=id-a"}}, {namesPush("other", "a"), nil},
				{namesPush("v", "a"), nil}, {namesPush("other", "a"), nil}, {namesPush("v", "a"), nil},
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			resolved := 0
			mentions := hostMentionsOf(&unansweredSelects{}, &resolved)

			for i, step := range tt.steps {
				// Act.
				set, send := mentions.offer(step.push)

				// Assert.
				var got []string
				if send {
					got = targetNames(set)
				}
				if !slices.Equal(got, step.want) {
					t.Fatalf("step %d sent %v, want %v", i, got, step.want)
				}
			}
			if resolved != tt.wantResolved {
				t.Fatalf("resolved %d sets, want %d", resolved, tt.wantResolved)
			}
		})
	}
}

// TestHostMentionsWaitsForTheSelectionsAnswer pins that a set never goes out
// in front of the switch that asked for it.
func TestHostMentionsWaitsForTheSelectionsAnswer(t *testing.T) {
	// Arrange: v's set was sent, then a select of v is being served.
	resolved := 0
	selects := &unansweredSelects{}
	mentions := hostMentionsOf(selects, &resolved)
	mentions.offer(namesPush("other", "a"))
	answer := selects.begin("v")

	// Act.
	_, early := mentions.offer(namesPush("v", "a", "b"))
	waiting := mentions.answered
	answer()

	// Assert.
	if early || waiting == nil {
		t.Fatalf("sent before the answer = %v, waiting for it = %v", early, waiting != nil)
	}
	<-waiting
	set, send := mentions.resume()
	if !send || !slices.Equal(targetNames(set), []string{"a=id-a", "b=id-b"}) {
		t.Fatalf("after the answer sent %v (%v), want the set in force", targetNames(set), send)
	}
}

// TestHostMentionsStopsWaitingForAWorkspaceSwitchedAwayFrom pins that a switch
// away before the answer leaves nothing to send, and nothing to wait for.
func TestHostMentionsStopsWaitingForAWorkspaceSwitchedAwayFrom(t *testing.T) {
	// Arrange.
	resolved := 0
	selects := &unansweredSelects{}
	mentions := hostMentionsOf(selects, &resolved)
	mentions.offer(namesPush("other", "a"))
	defer selects.begin("v")()
	mentions.offer(namesPush("v", "a", "b"))

	// Act.
	_, send := mentions.offer(namesPush("other", "a", "b"))

	// Assert.
	if send || mentions.answered != nil {
		t.Fatalf("sent = %v, still waiting = %v, want neither", send, mentions.answered != nil)
	}
}

// TestHostMentionsResumedWithNoRosterSendsNothing pins the empty half.
func TestHostMentionsResumedWithNoRosterSendsNothing(t *testing.T) {
	// Arrange.
	resolved := 0
	mentions := hostMentionsOf(&unansweredSelects{}, &resolved)

	// Act.
	_, send := mentions.resume()

	// Assert.
	if send || resolved != 0 {
		t.Fatalf("sent = %v after %d resolves, want nothing", send, resolved)
	}
}

// TestUnansweredSelectsEndWithTheLastAnswer pins the count: two selects of one
// workspace hold it until both are answered, and another workspace is free.
func TestUnansweredSelectsEndWithTheLastAnswer(t *testing.T) {
	// Arrange.
	selects := &unansweredSelects{}
	first, second := selects.begin("v"), selects.begin("v")
	answered := selects.unanswered("v")

	// Act.
	first()
	afterOne := selects.unanswered("v")
	second()

	// Assert.
	if afterOne == nil {
		t.Fatal("one answer of two released the workspace")
	}
	<-answered
	if selects.unanswered("v") != nil || selects.unanswered("other") != nil {
		t.Fatal("a workspace with no unanswered select is held")
	}
}

// TestASelectIsUnansweredUntilItsAnswerIsWritten pins the server's half: the
// select's own render runs while the select counts as unanswered, and the
// answered call leaves nothing counted.
func TestASelectIsUnansweredUntilItsAnswerIsWritten(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	selects := &h.Server.(*server).selects
	var during <-chan struct{}
	h.Verbs.selecting = func(ws ids.WorkspaceID) { during = selects.unanswered(ws) }

	// Act.
	_, err := h.Client.SelectWorkspace(context.Background(),
		connect.NewRequest(&zettelv1.SelectWorkspaceRequest{Workspace: ref()}))

	// Assert.
	if err != nil {
		t.Fatalf("SelectWorkspace: %v", err)
	}
	if during == nil {
		t.Fatal("the select did not count as unanswered while it was served")
	}
	<-during
}

// TestTheHostStreamSendsAHeldSetAfterTheSelectIsAnswered pins the stream end
// to end: the set a select's render makes due arrives once it is answered, and
// not while the select is served, though the stream goes on.
func TestTheHostStreamSendsAHeldSetAfterTheSelectIsAnswered(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	viewer := string(testWorkspaceID)
	h.Sidebar.topic.Publish(namesPush("other", "a"))
	stream := dialHostStream(t, h, ctx)
	receiveHostMentionTargets(t, stream)
	early := false
	h.Verbs.selecting = func(ws ids.WorkspaceID) {
		h.Sidebar.topic.Publish(namesPush(viewer, "a", "b"))
		// Each click the stream carries gives it a turn to take the roster.
		for range 5 {
			h.Server.(*server).hostEventStream(ws).Emit(&zettelv1.WatchHostWorkspaceResponse{
				Push: &zettelv1.WatchHostWorkspaceResponse_FinalResponseClicked{
					FinalResponseClicked: &zettelv1.HostWorkspaceFinalResponseClicked{},
				},
			})
			for stream.Receive() && stream.Msg().GetFinalResponseClicked() == nil {
				early = early || stream.Msg().GetMentionTargets() != nil
			}
		}
	}

	// Act.
	_, err := h.Client.SelectWorkspace(ctx, connect.NewRequest(&zettelv1.SelectWorkspaceRequest{Workspace: ref()}))

	// Assert.
	if err != nil {
		t.Fatalf("SelectWorkspace: %v", err)
	}
	if early {
		t.Fatal("the set was sent while the select was still served")
	}
	if got := targetNames(receiveHostMentionTargets(t, stream)); !slices.Equal(got, []string{"a=id-a", "b=id-b"}) {
		t.Fatalf("the set after the select = %v", got)
	}
}
