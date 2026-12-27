package server

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/protohelpers/rosterwalk"
)

// editorRequest is the editor's roster request.
func editorRequest() *zettelv1.WatchWorkspaceRosterRequest {
	return &zettelv1.WatchWorkspaceRosterRequest{
		Reader: &zettelv1.WatchWorkspaceRosterRequest_Editor{Editor: &zettelv1.WatchWorkspaceRosterReaderEditor{}},
	}
}

// sidebarNode is an open row named ID with every field only a sidebar draws.
func sidebarNode(id string) *frontendv1.RosterOpenRow {
	node := openNode(rowNamed(id, id), 1)
	node.FoldCover = &frontendv1.RosterOpenRowFoldCover{
		Cover:          &frontendv1.RosterOpenRowFoldCover_Hidden{Hidden: &frontendv1.RosterOpenRowFoldCoverHidden{}},
		DrawnIfCovered: true,
	}
	node.FoldHides = &frontendv1.RosterFoldHides{}
	return node
}

// sidebarRoster is a push at REVISION with every field only a sidebar draws:
// on the tree, on its backlog, on a row, on a child and on a row of another
// repository's block.
func sidebarRoster(revision uint64) *frontendv1.RosterPush {
	lead := sidebarNode("a")
	lead.Children = []*frontendv1.RosterOpenRow{sidebarNode("child")}
	lead.RepositoryBlocks = []*frontendv1.RosterOpenRowRepositoryBlock{{Rows: []*frontendv1.RosterOpenRow{sidebarNode("block")}}}
	push := rosterOf(revision, lead)
	push.Workspaces.ColdGates = []*frontendv1.RosterColdGate{{}}
	push.Workspaces.Backlog = &frontendv1.RosterBacklogSection{
		BacklogRows: &frontendv1.RosterBacklogRows{Rows: []*frontendv1.RosterBacklogRow{{Row: rowNamed("h", "H")}}},
		Spaces:      &frontendv1.RosterBacklogSpaces{},
	}
	return push
}

// sidebarOnly names the fields only a sidebar draws that TREE carries.
func sidebarOnly(tree *frontendv1.WorkspaceRoster) []string {
	var out []string
	if len(tree.GetColdGates()) > 0 {
		out = append(out, "cold_gates")
	}
	if tree.GetBacklog().GetSpaces() != nil {
		out = append(out, "backlog.spaces")
	}
	for _, row := range rosterwalk.OpenRows(tree) {
		if row.GetFoldCover().GetDrawnIfCovered() || row.FoldHides != nil {
			out = append(out, "row "+rosterwalk.RowID(row.GetRow()))
		}
	}
	return out
}

func TestTheEditorsRosterLeavesOutWhatOnlyASidebarDraws(t *testing.T) {
	tests := []struct {
		name string
		req  *zettelv1.WatchWorkspaceRosterRequest
		want int
	}{
		{name: "the editor is sent none of it", req: editorRequest(), want: 0},
		{name: "a reader that states nothing is sent all of it", req: &zettelv1.WatchWorkspaceRosterRequest{}, want: 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			sent := &rosterStreams{trim: rosterTrimFor(tt.req)}

			// Act.
			frame := sent.unsent(sidebarRoster(1))

			// Assert.
			if got := sidebarOnly(frame.GetWorkspaces()); len(got) != tt.want {
				t.Fatalf("the tree carries %v, want %d of them", got, tt.want)
			}
			if got := len(frame.GetWorkspaces().GetBacklog().GetBacklogRows().GetRows()); got != 1 {
				t.Fatalf("the tree carries %d backlogged rows, want 1", got)
			}
		})
	}
}

// TestTheEditorIsSentEveryRowsFoldCoverArm pins the one fact its workspace
// chords pass over a hidden row by.
func TestTheEditorIsSentEveryRowsFoldCoverArm(t *testing.T) {
	// Arrange.
	sent := &rosterStreams{trim: rosterTrimFor(editorRequest())}

	// Act.
	frame := sent.unsent(sidebarRoster(1))

	// Assert.
	rows := rosterwalk.OpenRows(frame.GetWorkspaces())
	if len(rows) != 3 {
		t.Fatalf("the tree carries %d open rows, want 3", len(rows))
	}
	for _, row := range rows {
		if row.GetFoldCover().GetHidden() == nil {
			t.Errorf("row %s carries fold cover %v, want hidden", rosterwalk.RowID(row.GetRow()), row.GetFoldCover())
		}
	}
}

// TestTrimmingTheEditorsTreeLeavesTheSharedRosterWhole pins that every other
// subscriber still reads the whole roster the topic holds.
func TestTrimmingTheEditorsTreeLeavesTheSharedRosterWhole(t *testing.T) {
	// Arrange.
	push := sidebarRoster(1)
	before := proto.Clone(push)
	sent := &rosterStreams{trim: rosterTrimFor(editorRequest())}

	// Act.
	sent.unsent(push)

	// Assert.
	if !proto.Equal(before, push) {
		t.Fatal("the editor's trim changed the roster every subscriber shares")
	}
}

// TestTrimmingARosterWithNoBacklogClearsTheRest pins the unset section.
func TestTrimmingARosterWithNoBacklogClearsTheRest(t *testing.T) {
	// Arrange.
	tree, _ := rosterwalk.Split(sidebarRoster(1).GetWorkspaces())
	tree.Backlog = nil

	// Act.
	trimForEditor(tree)

	// Assert.
	if got := sidebarOnly(tree); len(got) != 0 {
		t.Fatalf("the tree still carries %v", got)
	}
}

// TestTheEditorIsSentNoTreeForAChangeItDrawsNothingFrom pins the push the
// editor is spared, end to end, and that its revision still advances.
func TestTheEditorIsSentNoTreeForAChangeItDrawsNothingFrom(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := sidebarRoster(1)
	h.Sidebar.topic.Publish(first)
	stream, err := h.Client.WatchWorkspaceRoster(ctx, connect.NewRequest(editorRequest()))
	if err != nil {
		t.Fatalf("open the roster stream: %v", err)
	}
	receiveRosterPush(t, stream)
	second := sidebarRoster(2)
	second.Workspaces.ColdGates = nil
	second.Workspaces.Repository.Spaces[0].FoldHides = nil
	second.RecentlyMerged, second.Finished = first.RecentlyMerged, first.Finished

	// Act.
	h.Sidebar.topic.Publish(second)
	frame := receiveRosterPush(t, stream)

	// Assert.
	if frame.GetWorkspaces() != nil || len(frame.GetRows()) != 0 {
		t.Fatalf("the change carried a tree or rows: %v", frame)
	}
	if frame.GetRevision() != 2 || baseOf(t, frame) != 1 {
		t.Fatalf("the change is revision %d on %d, want 2 on 1", frame.GetRevision(), baseOf(t, frame))
	}
}
