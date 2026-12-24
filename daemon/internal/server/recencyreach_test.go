package server

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect"

	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// streamReleaseBound bounds a cancelled WatchDaemon stream's handler
// returning and running its releases: 41µs measured on 2026-11-19 on an idle
// host, the bound left at a quarter second for a goroutine waiting its turn
// on a host the merge gate loads.
const streamReleaseBound = 250 * time.Millisecond

// olderReach is a reach of ID by `s-[` in PRESSES.
func olderReach(id string, presses uint32) *zettelv1.RecencyReach {
	return &zettelv1.RecencyReach{
		Workspace: &workspacev1.WorkspaceRef{Id: id, Dir: "/repo/" + id},
		Direction: &zettelv1.RecencyReach_Older{Older: &zettelv1.RecencyReachOlder{Presses: presses}},
	}
}

// newerReach is a reach of ID by `s-]` in PRESSES.
func newerReach(id string, presses uint32) *zettelv1.RecencyReach {
	return &zettelv1.RecencyReach{
		Workspace: &workspacev1.WorkspaceRef{Id: id, Dir: "/repo/" + id},
		Direction: &zettelv1.RecencyReach_Newer{Newer: &zettelv1.RecencyReachNewer{Presses: presses}},
	}
}

// Emacs's own report names no daemon that sent it on, so it goes unmarked.
func reportRecencyReach(t *testing.T, h *harness, reaches ...*zettelv1.RecencyReach) (*zettelv1.ReportRecencyReachResponse, error) {
	t.Helper()
	resp, err := h.Unmarked.ReportRecencyReach(context.Background(),
		connect.NewRequest(&zettelv1.ReportRecencyReachRequest{Reaches: reaches}))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

func TestAnEmacsStreamStandsAnEmptyRecencyReach(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Act
	emacsDaemonStream(t, h, ctx, unfocusedEditor())

	// Assert
	reach, standing := h.Sidebar.heldRecencyReach()
	if !standing || len(reach) != 0 {
		t.Fatalf("held reach = (%v, %v), want an empty reach standing", reach, standing)
	}
}

func TestReportRecencyReachInstallsEachGutter(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	emacsDaemonStream(t, h, ctx, unfocusedEditor())

	// Act
	resp, err := reportRecencyReach(t, h, olderReach("a", 1), newerReach("b", 2))

	// Assert
	if err != nil || resp.GetSuccess() == nil {
		t.Fatalf("ReportRecencyReach = (%v, %v), want success", resp, err)
	}
	reach, _ := h.Sidebar.heldRecencyReach()
	if got := reach[ids.WorkspaceID("a")].GetOlder().GetPresses(); got != 1 {
		t.Errorf("a's gutter = %v, want older in 1", reach["a"])
	}
	if got := reach[ids.WorkspaceID("b")].GetNewer().GetPresses(); got != 2 {
		t.Errorf("b's gutter = %v, want newer in 2", reach["b"])
	}
}

func TestReportRecencyReachWithNoEmacsStreamIsRefused(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	resp, err := reportRecencyReach(t, h, olderReach("a", 1))

	// Assert
	if err != nil || resp.GetError().GetNoEmacsStream() == nil {
		t.Fatalf("ReportRecencyReach = (%v, %v), want the no_emacs_stream arm", resp, err)
	}
	if _, standing := h.Sidebar.heldRecencyReach(); standing {
		t.Fatal("a refused report stood a reach")
	}
}

func TestTheEmacsStreamsEndClearsItsRecencyReach(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Sidebar.recencyReleased = make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	emacsDaemonStream(t, h, ctx, unfocusedEditor())
	if _, err := reportRecencyReach(t, h, olderReach("a", 1)); err != nil {
		t.Fatalf("ReportRecencyReach: %v", err)
	}

	// Act
	cancel()

	// Assert
	select {
	case <-h.Sidebar.recencyReleased:
	case <-time.After(streamReleaseBound):
		t.Fatalf("the stream's end did not release its reach within %v", streamReleaseBound)
	}
	if _, standing := h.Sidebar.heldRecencyReach(); standing {
		t.Fatal("the stream's end left its reach standing")
	}
}

// heldPresses is the presses of `s-[` H's roster draws for workspace A.
func heldPresses(h *harness) uint32 {
	reach, _ := h.Sidebar.heldRecencyReach()
	return reach["a"].GetOlder().GetPresses()
}

func TestARecencyReachIsHeldByEveryLiveDaemon(t *testing.T) {
	// Arrange
	peer, _ := liveDaemon(t, "daemon-peer")
	holder, _, _ := holderWith(t, peer, emacsOf(unfocusedEditor(), 77))

	// Act
	resp, err := reportRecencyReach(t, holder, olderReach("a", 1))

	// Assert
	if err != nil || resp.GetSuccess() == nil {
		t.Fatalf("ReportRecencyReach = (%v, %v), want success", resp, err)
	}
	if got := heldPresses(peer); got != 1 {
		t.Fatalf("the other daemon draws %d presses, want the one reach", got)
	}
}

func TestARecencyReachADaemonSentOnIsToldToNobody(t *testing.T) {
	// Arrange
	peer, _ := liveDaemon(t, "daemon-peer")
	holder, _, _ := holderWith(t, peer, emacsOf(unfocusedEditor(), 77))
	req := connect.NewRequest(&zettelv1.ReportRecencyReachRequest{Reaches: []*zettelv1.RecencyReach{olderReach("a", 1)}})
	req.Header().Set(ForwardedHeader, "1")

	// Act
	resp, err := holder.Client.ReportRecencyReach(context.Background(), req)

	// Assert
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("ReportRecencyReach = (%v, %v), want success", resp, err)
	}
	if here, there := heldPresses(holder), heldPresses(peer); here != 1 || there != 0 {
		t.Fatalf("presses (here %d, on the other daemon %d), want it taken here alone", here, there)
	}
}

func TestADaemonThatFailsARecencyReachLeavesTheReportStanding(t *testing.T) {
	// Arrange
	holder, log := liveDaemon(t, "daemon-holder")
	dialEmacsDaemon(t, holder, testStreamContext(t), emacsDaemonRequest)
	broken := brokenDaemon(t, func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) })
	holder.Peers.set(broken)

	// Act
	resp, err := reportRecencyReach(t, holder, olderReach("a", 1))

	// Assert
	if err != nil || resp.GetSuccess() == nil || heldPresses(holder) != 1 {
		t.Fatalf("ReportRecencyReach = (%v, %v), want this daemon's own success", resp, err)
	}
	record, recorded := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: opRecencyReach})
	if !recorded || record.Context["target"] != broken {
		t.Fatalf("records = %+v, want one ERROR naming the daemon", log.Records())
	}
}

func TestADaemonTheEditorIsStoodOnIsToldTheReachEmacsReported(t *testing.T) {
	// Arrange
	holder, _ := liveDaemon(t, "daemon-holder")
	dialEmacsDaemon(t, holder, testStreamContext(t), emacsDaemonRequest)
	if _, err := reportRecencyReach(t, holder, olderReach("a", 1)); err != nil {
		t.Fatalf("ReportRecencyReach: %v", err)
	}
	successor, _ := liveDaemon(t, "daemon-successor", "daemon-holder")
	holder.Peers.set(hostOf(t, successor))

	// Act
	holder.Server.(*server).RelayEditors()

	// Assert
	if got := heldPresses(successor); got != 1 {
		t.Fatalf("the successor draws %d presses, want the reach Emacs reported before it ran", got)
	}
}

func TestTheReachStandsThroughAMoveOfTheStream(t *testing.T) {
	// Arrange
	h, _ := liveDaemon(t, "daemon-elder")
	dialEmacsDaemon(t, h, testStreamContext(t), emacsDaemonRequest)
	if _, err := reportRecencyReach(t, h, olderReach("a", 1)); err != nil {
		t.Fatalf("ReportRecencyReach: %v", err)
	}

	// Act
	relayedStream(t, h, relayRequest("daemon-successor", "daemon-elder"))

	// Assert
	if got := heldPresses(h); got != 1 {
		t.Fatalf("the daemon draws %d presses, want the reach kept while the stream moves", got)
	}
}

func TestAnEmacsThatArrivesAnewIsStoodElsewhereWithNoReach(t *testing.T) {
	// Arrange: an Emacs that reported a reach is gone.
	holder, _ := liveDaemon(t, "daemon-holder")
	holder.Sidebar.recencyReleased = make(chan struct{}, 2)
	ctx, cancel := context.WithCancel(context.Background())
	dialEmacsDaemon(t, holder, ctx, emacsDaemonRequest)
	if _, err := reportRecencyReach(t, holder, olderReach("a", 1)); err != nil {
		t.Fatalf("ReportRecencyReach: %v", err)
	}
	cancel()
	<-holder.Sidebar.recencyReleased
	dialEmacsDaemon(t, holder, testStreamContext(t), emacsDaemonRequest)
	peer, _ := liveDaemon(t, "daemon-peer")
	holder.Peers.set(hostOf(t, peer))

	// Act
	holder.Server.(*server).RelayEditors()

	// Assert
	if got := heldPresses(peer); got != 0 {
		t.Fatalf("the other daemon draws %d presses, want none of the departed Emacs's", got)
	}
}

func TestAMalformedRecencyReachIsInvalid(t *testing.T) {
	cases := []struct {
		name    string
		reaches []*zettelv1.RecencyReach
	}{
		{name: "no workspace", reaches: []*zettelv1.RecencyReach{{
			Direction: &zettelv1.RecencyReach_Older{Older: &zettelv1.RecencyReachOlder{Presses: 1}},
		}}},
		{name: "a workspace reached twice", reaches: []*zettelv1.RecencyReach{olderReach("a", 1), newerReach("a", 1)}},
		{name: "no direction", reaches: []*zettelv1.RecencyReach{{Workspace: &workspacev1.WorkspaceRef{Id: "a", Dir: "/repo/a"}}}},
		{name: "zero older presses", reaches: []*zettelv1.RecencyReach{olderReach("a", 0)}},
		{name: "zero newer presses", reaches: []*zettelv1.RecencyReach{newerReach("a", 0)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			emacsDaemonStream(t, h, ctx, unfocusedEditor())

			// Act
			_, err := reportRecencyReach(t, h, tc.reaches...)

			// Assert
			var cerr *connect.Error
			if !errors.As(err, &cerr) || cerr.Code() != connect.CodeInvalidArgument {
				t.Fatalf("ReportRecencyReach error = %v, want InvalidArgument", err)
			}
			if reach, _ := h.Sidebar.heldRecencyReach(); len(reach) != 0 {
				t.Fatalf("held reach = %v, want the invalid report to change nothing", reach)
			}
		})
	}
}
