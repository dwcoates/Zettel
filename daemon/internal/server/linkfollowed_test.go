package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/workspaceapi"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// The records one telling ends on, and the one it follows a move with.
const (
	linkRecorded    = "recorded the followed link as the user's interaction with the workspace"
	linkNotRecorded = "the followed link was not recorded as the user's interaction; its workspace is not viewed by it"
	linkPredated    = "the daemon that serves the followed link's workspace is of an older build with no way to be told of one; the workspace is not viewed by it"
	linkMoved       = "the daemon told of the followed link no longer serves its workspace; where it went is read again"
)

// testTellingBound is the exit's own bound on the same wait (cmd/zettel's
// loopJoinBound); the telling has already recorded its end when it is waited on.
const testTellingBound = 2 * time.Second

// linkClicked is when every click of these tests was made, to the millisecond
// one daemon tells another.
var linkClicked = time.UnixMilli(1766544000123)

func linkFollowedAt(ms int64) *zettelv1.UserInteraction {
	return &zettelv1.UserInteraction{Kind: &zettelv1.UserInteraction_LinkFollowed{
		LinkFollowed: &zettelv1.UserInteractionLinkFollowed{FollowedAtMs: ms}}}
}

// linkDaemons is the daemon that takes a click on a link of ws-2's page, and
// another that may serve ws-2.
type linkDaemons struct {
	here, there *harness
	from        *workspacev1.WorkspaceRef
	log         *dlog.TestLogger
	// rows are the addresses ws-2's serving row names, one a read and the last
	// ever after; empty names no other daemon. Only the telling reads them.
	rows   []string
	rowErr error
}

func newLinkDaemons(t *testing.T) *linkDaemons {
	t.Helper()
	d := &linkDaemons{log: dlog.NewTestLogger(), rows: []string{""}}
	d.here, d.from = swapHarness(t)
	d.there, _ = swapHarness(t)
	d.here.Surfaces.workspace = d.log
	surface := d.here.Server.(*server)
	surface.now = func() time.Time { return linkClicked }
	surface.deps.ServingElsewhere = func(context.Context, ids.WorkspaceID) (string, bool, error) {
		row := d.rows[0]
		if len(d.rows) > 1 {
			d.rows = d.rows[1:]
		}
		return row, row != "", d.rowErr
	}
	holdEditor(d.here)
	return d
}

// stands sets this daemon's standing toward ws-2.
func (d *linkDaemons) stands(standing deployapi.Standing) {
	d.here.Rollout.standings = map[ids.WorkspaceID]deployapi.Standing{"ws-2": standing}
}

// click follows a link of ws-2's page to the harness's own workspace.
func (d *linkDaemons) click(t *testing.T) *zettelv1.SelectInEditorResponse {
	t.Helper()
	resp, err := d.here.Unmarked.SelectInEditor(testStreamContext(t),
		connect.NewRequest(&zettelv1.SelectInEditorRequest{Workspace: ref(), FollowedFrom: d.from}))
	if err != nil {
		t.Fatalf("SelectInEditor: %v", err)
	}
	return resp.Msg
}

// ended waits for the telling to end on MESSAGE.
func (d *linkDaemons) ended(t *testing.T, level, message string) dlog.Record {
	t.Helper()
	record, err := d.log.Await(context.Background(), dlog.RecordQuery{Level: level, Operation: "SelectInEditor", Message: message})
	if err != nil {
		t.Fatalf("the telling never ended on %q: %v", message, err)
	}
	return record
}

func TestAFollowedLinkIsToldToTheDaemonThatServesItsWorkspace(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, d *linkDaemons)
		// wantHere and wantThere are how often each daemon's verb was told.
		wantHere, wantThere int
		wantMoves           int
	}{
		{name: "served here", wantHere: 1, arrange: func(*testing.T, *linkDaemons) {}},
		{name: "served by the older daemon", wantThere: 1, arrange: func(t *testing.T, d *linkDaemons) {
			d.stands(deployapi.StandingNotYetAdopted)
			d.rows = []string{hostOf(t, d.there)}
		}},
		{name: "handed on to the newer daemon", wantThere: 1, arrange: func(t *testing.T, d *linkDaemons) {
			d.stands(deployapi.StandingTransferringAway)
			d.here.Rollout.successor = hostOf(t, d.there)
		}},
		{name: "being adopted here", wantHere: 1, arrange: func(_ *testing.T, d *linkDaemons) {
			d.stands(deployapi.StandingNotYetAdopted)
		}},
		{name: "moved here while the older daemon was asked", wantHere: 1, wantMoves: 1, arrange: func(t *testing.T, d *linkDaemons) {
			d.stands(deployapi.StandingNotYetAdopted)
			d.rows = []string{hostOf(t, d.there), ""}
			d.there.Server.(*server).deps.Ownership = standingOf{"ws-2": workspaceapi.StandingTransferringAway}
		}},
		{name: "moved on while it was being recorded here", wantHere: 1, wantThere: 1, wantMoves: 1, arrange: func(t *testing.T, d *linkDaemons) {
			successor := hostOf(t, d.there)
			d.here.Verbs.followErr = func(ids.WorkspaceID) error {
				d.stands(deployapi.StandingTransferringAway)
				d.here.Rollout.successor = successor
				return &workspaceapi.Refusal{Arm: workspaceapi.ArmTransferringAway, Reason: "handed on"}
			}
		}},
		{name: "the older daemon is gone and this one adopts it", wantHere: 1, wantMoves: 1, arrange: func(t *testing.T, d *linkDaemons) {
			d.stands(deployapi.StandingNotYetAdopted)
			d.rows = []string{goneAddress(t), ""}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d := newLinkDaemons(t)
			tt.arrange(t, d)

			// Act
			resp := d.click(t)
			d.ended(t, "info", linkRecorded)

			// Assert
			if resp.GetSuccess().GetRelayed() == nil {
				t.Fatalf("result = %v, want the click relayed", resp.GetResult())
			}
			if here, there := len(d.here.Verbs.followed), len(d.there.Verbs.followed); here != tt.wantHere || there != tt.wantThere {
				t.Fatalf("told %d here and %d there, want %d and %d", here, there, tt.wantHere, tt.wantThere)
			}
			for _, told := range []chan followedLink{d.here.Verbs.followed, d.there.Verbs.followed} {
				for range len(told) {
					if link := <-told; link.ws != "ws-2" || !link.at.Equal(linkClicked) {
						t.Fatalf("told of %+v, want ws-2 at the click's instant %v", link, linkClicked)
					}
				}
			}
			if moves := dlog.FilterRecords(d.log.Records(), dlog.RecordQuery{Level: "info", Message: linkMoved}); len(moves) != tt.wantMoves {
				t.Fatalf("moves recorded = %+v, want %d", moves, tt.wantMoves)
			}
		})
	}
}

func TestAFollowedLinkNoDaemonTookIsAnErrorRecord(t *testing.T) {
	older := func(address func(t *testing.T) string) func(*testing.T, *linkDaemons) {
		return func(t *testing.T, d *linkDaemons) {
			d.stands(deployapi.StandingNotYetAdopted)
			d.rows = []string{address(t)}
		}
	}
	tests := []struct {
		name    string
		arrange func(t *testing.T, d *linkDaemons)
		// wantCause is what the record's cause names.
		wantCause string
	}{
		{name: "the store failed here", wantCause: "the store is gone", arrange: func(_ *testing.T, d *linkDaemons) {
			d.here.Verbs.followErr = func(ids.WorkspaceID) error { return errors.New("the store is gone") }
		}},
		{name: "the other daemon failed", wantCause: "Internal Server Error", arrange: older(func(t *testing.T) string {
			return brokenDaemon(t, func(w http.ResponseWriter) { http.Error(w, "Internal Server Error", http.StatusInternalServerError) })
		})},
		{name: "the other daemon refused it", wantCause: "unknown_workspace", arrange: older(func(t *testing.T) string {
			// A daemon whose registry does not hold ws-2.
			return hostOf(t, newHarness(t))
		})},
		{name: "the other daemon answered nothing this build knows", wantCause: "answered no outcome this build knows", arrange: older(func(t *testing.T) string {
			return answeringDaemon(t, func() (*zettelv1.ReportUserInteractionResponse, error) {
				return &zettelv1.ReportUserInteractionResponse{}, nil
			})
		})},
		{name: "the other daemon is gone and no other serves it", wantCause: "no daemon asked serves the workspace", arrange: older(goneAddress)},
		{name: "who serves it could not be read", wantCause: "could not be resolved", arrange: func(_ *testing.T, d *linkDaemons) {
			d.stands(deployapi.StandingNotYetAdopted)
			d.rowErr = errors.New("the serving row is unreadable")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d := newLinkDaemons(t)
			tt.arrange(t, d)

			// Act
			resp := d.click(t)
			record := d.ended(t, "error", linkNotRecorded)

			// Assert
			if resp.GetSuccess().GetRelayed() == nil {
				t.Fatalf("result = %v, want the click answered whatever became of the telling", resp.GetResult())
			}
			if cause := fmt.Sprint(record.Context["cause"]); !strings.Contains(cause, tt.wantCause) {
				t.Fatalf("cause = %q, want it to name %q", cause, tt.wantCause)
			}
		})
	}
}

// TestAFollowedLinkAnOlderBuildCannotBeToldOfIsNoError: the one deploy that
// brings the telling meets a daemon that refuses it as a request it cannot read.
func TestAFollowedLinkAnOlderBuildCannotBeToldOfIsNoError(t *testing.T) {
	// Arrange
	d := newLinkDaemons(t)
	d.stands(deployapi.StandingNotYetAdopted)
	d.rows = []string{answeringDaemon(t, func() (*zettelv1.ReportUserInteractionResponse, error) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("interaction: no kind"))
	})}

	// Act
	d.click(t)
	record := d.ended(t, "info", linkPredated)

	// Assert
	if cause := fmt.Sprint(record.Context["cause"]); !strings.Contains(cause, "interaction: no kind") {
		t.Fatalf("cause = %q, want the older daemon's own answer", cause)
	}
	if failed := dlog.FilterRecords(d.log.Records(), dlog.RecordQuery{Level: "error"}); len(failed) != 0 {
		t.Fatalf("errors recorded = %+v, want none", failed)
	}
}

// answeringDaemon is another daemon that answers every report as ANSWER does.
func answeringDaemon(t *testing.T, answer func() (*zettelv1.ReportUserInteractionResponse, error)) string {
	t.Helper()
	handler := connect.NewUnaryHandler(zettelv1connect.ZettelReportUserInteractionProcedure,
		func(context.Context, *connect.Request[zettelv1.ReportUserInteractionRequest]) (*connect.Response[zettelv1.ReportUserInteractionResponse], error) {
			msg, err := answer()
			if err != nil {
				return nil, err
			}
			return connect.NewResponse(msg), nil
		})
	daemon := httptest.NewServer(H2C(handler, dlog.Nowhere()))
	t.Cleanup(daemon.Close)
	return strings.TrimPrefix(daemon.URL, "http://")
}

// holdTelling has ws-2 served by a daemon that answers only once let go, and
// answers when it is asked and the letting go, which the test's end does too.
func (d *linkDaemons) holdTelling(t *testing.T) (asked <-chan struct{}, letGo func()) {
	t.Helper()
	reached, held := make(chan struct{}), make(chan struct{})
	d.stands(deployapi.StandingNotYetAdopted)
	d.rows = []string{brokenDaemon(t, func(w http.ResponseWriter) {
		close(reached)
		<-held
		w.WriteHeader(http.StatusInternalServerError)
	})}
	letGo = sync.OnceFunc(func() { close(held) })
	// Registered after that daemon's own close, so it runs before it.
	t.Cleanup(letGo)
	return reached, letGo
}

func TestAnExitWaitsForTheLinksStillBeingTold(t *testing.T) {
	// Arrange: a telling the other daemon holds.
	d := newLinkDaemons(t)
	surface := d.here.Server
	asked, _ := d.holdTelling(t)
	d.click(t)
	<-asked

	// Act: the exit's wait ends at its bound, and the close ends the telling.
	toldInTime := surface.AwaitLinksTold(time.Nanosecond)
	if err := surface.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	d.ended(t, "error", linkNotRecorded)

	// Assert
	if toldInTime {
		t.Fatal("the wait answered that every link was told while one was held")
	}
	if !surface.AwaitLinksTold(testTellingBound) {
		t.Fatal("a telling outlived the surface's close")
	}
}

func TestAClickIsAnsweredWhileTheOtherDaemonIsStillBeingTold(t *testing.T) {
	// Arrange
	d := newLinkDaemons(t)
	asked, letGo := d.holdTelling(t)

	// Act: the answer comes with that daemon still holding its call.
	resp := d.click(t)
	<-asked
	ended := dlog.FilterRecords(d.log.Records(), dlog.RecordQuery{Message: linkNotRecorded})
	letGo()

	// Assert
	if resp.GetSuccess().GetRelayed() == nil || len(ended) != 0 {
		t.Fatalf("result = %v with the telling ended %v, want the click relayed while the telling stands", resp.GetResult(), ended)
	}
	d.ended(t, "error", linkNotRecorded)
}

func TestARefusedSwitchStillTellsOfTheLinkItFollowed(t *testing.T) {
	// Arrange: no editor stands, and the daemon's own select is refused.
	h, from := swapHarness(t)
	h.Verbs.selectErr = errors.New("the store is gone")

	// Act
	_, err := h.Unmarked.SelectInEditor(context.Background(),
		connect.NewRequest(&zettelv1.SelectInEditorRequest{Workspace: ref(), FollowedFrom: from}))

	// Assert
	if err == nil {
		t.Fatal("SelectInEditor succeeded, want the select's failure")
	}
	if told := <-h.Verbs.followed; told.ws != "ws-2" {
		t.Fatalf("told of a link followed in %q, want ws-2", told.ws)
	}
}

// ---- the daemon told -------------------------------------------------------

func TestAnotherDaemonsFollowedLinkWaitsOutAnAdoptionUnderWay(t *testing.T) {
	tests := []struct {
		name       string
		standing   workspaceapi.Standing
		reached    workspaceapi.Standing
		awaitErr   error
		wantAwaits int
		wantTold   int
	}{
		{name: "a workspace served here takes it at once", standing: workspaceapi.StandingOwned, wantTold: 1},
		{name: "one being adopted takes it once adopted", standing: workspaceapi.StandingNotYetAdopted, reached: workspaceapi.StandingOwned, wantAwaits: 1, wantTold: 1},
		{name: "one never adopted refuses it", standing: workspaceapi.StandingNotYetAdopted, reached: workspaceapi.StandingNotYetAdopted, awaitErr: errors.New("the bound fired"), wantAwaits: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			owner := &adoptingOwnership{fakeOwnership: fakeOwnership{standing: tt.standing}, reached: tt.reached, awaitErr: tt.awaitErr}
			h := newHarness(t, func(d *Deps) { d.Ownership = owner })

			// Act
			resp, err := h.Client.ReportUserInteraction(context.Background(), connect.NewRequest(
				&zettelv1.ReportUserInteractionRequest{Workspace: ref(), Interaction: linkFollowedAt(linkClicked.UnixMilli())}))

			// Assert
			if err != nil {
				t.Fatalf("ReportUserInteraction: %v", err)
			}
			if told := len(h.Verbs.followed); owner.awaits != tt.wantAwaits || told != tt.wantTold {
				t.Fatalf("awaits = %d, told = %d; want %d and %d", owner.awaits, told, tt.wantAwaits, tt.wantTold)
			}
			if tt.wantTold == 0 {
				if resp.Msg.GetError().GetNotYetAdopted() == nil {
					t.Fatalf("answer = %v, want not_yet_adopted", resp.Msg)
				}
				return
			}
			if link := <-h.Verbs.followed; resp.Msg.GetSuccess() == nil || !link.at.Equal(linkClicked) || len(h.Verbs.interactions) != 0 {
				t.Fatalf("answer = %v, told of %+v; want success for the click's own instant alone", resp.Msg, link)
			}
		})
	}
}

func TestAClientsReportWaitsOnNoAdoption(t *testing.T) {
	// Arrange
	owner := &adoptingOwnership{fakeOwnership: fakeOwnership{standing: workspaceapi.StandingNotYetAdopted}, reached: workspaceapi.StandingOwned}
	h := newHarness(t, func(d *Deps) { d.Ownership = owner })

	// Act
	resp, err := h.Client.ReportUserInteraction(context.Background(), connect.NewRequest(&zettelv1.ReportUserInteractionRequest{
		Workspace:   ref(),
		Interaction: &zettelv1.UserInteraction{Kind: &zettelv1.UserInteraction_FeedScrolled{FeedScrolled: &zettelv1.UserInteractionFeedScrolled{}}},
	}))

	// Assert
	if err != nil || resp.Msg.GetError().GetNotYetAdopted() == nil || owner.awaits != 0 {
		t.Fatalf("answer = %v, %v after %d waits; want not_yet_adopted at once", resp, err, owner.awaits)
	}
}
