package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"
	"zettel/protohelpers/carry"

	"zettel/daemon/internal/desktopnotify"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/logging/clock/clocktest"
)

// ---- the two daemons of these tests ----

// liveDaemon is a harness serving as daemon INSTANCE, which booted while
// ELDERS ran, and its log.
func liveDaemon(t *testing.T, instance string, elders ...string) (*harness, *dlog.TestLogger) {
	t.Helper()
	log := dlog.NewTestLogger()
	h := newHarness(t, func(d *Deps) {
		d.Instance = ids.InstanceID(instance)
		d.Log = surfacesInto(log)
	})
	h.Peers.elders = elders
	return h, log
}

// awaitRelayRecord waits until LOG holds the relay record MESSAGE.
func awaitRelayRecord(t *testing.T, log *dlog.TestLogger, message string) dlog.Record {
	t.Helper()
	record, err := log.Await(context.Background(), dlog.RecordQuery{Operation: opEditorRelay, Message: message})
	if err != nil {
		t.Fatalf("the relay never recorded %q: %v", message, err)
	}
	return record
}

const (
	standsElsewhere = "the editor stands on another live daemon"
	standsHere      = "the editor stands here through the daemon holding its stream"
	relayBroke      = "the relay to another daemon broke; the editor stands there no more, and what that daemon has for it reaches nothing"
)

// holderWith answers a daemon holding the test Emacs's own stream with PEER as
// its one other live daemon, once the editor stands there, and the stream past
// its verdict.
func holderWith(t *testing.T, peer *harness, emacs *zettelv1.WatchDaemonEmacs) (*harness, *dlog.TestLogger, *connect.ServerStreamForClient[zettelv1.WatchDaemonResponse]) {
	t.Helper()
	holder, log := liveDaemon(t, "daemon-holder")
	holder.Peers.set(hostOf(t, peer))
	stream := dialEmacsDaemon(t, holder, testStreamContext(t), &zettelv1.WatchDaemonRequest{Client: &zettelv1.WatchDaemonRequest_Emacs{Emacs: emacs}})
	awaitRelayRecord(t, log, standsElsewhere)
	return holder, log, stream
}

// testStreamContext is a stream's context, ended with the test.
func testStreamContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return ctx
}

// emacsOf is the test Emacs as it connects, with FOCUS and process PID.
func emacsOf(focus *zettelv1.EditorFocus, pid int32) *zettelv1.WatchDaemonEmacs {
	return &zettelv1.WatchDaemonEmacs{ElispBuild: "elisp-test", Focus: focus, Instance: testEditorInstance(), Process: &zettelv1.EditorProcess{Pid: pid}}
}

// relayRequest is the relay daemon HOLDER opens for the test Emacs.
func relayRequest(holder string, elders ...string) *zettelv1.RelayEditorRequest {
	return &zettelv1.RelayEditorRequest{
		Editor: testEditorInstance(), Focus: unfocusedEditor(),
		Holder: &zettelv1.EditorHolder{Instance: holder, Elders: elders, Stream: 1},
	}
}

// relayedStream opens HOLDER's relay to H and takes its attached frame.
func relayedStream(t *testing.T, h *harness, req *zettelv1.RelayEditorRequest) *connect.ServerStreamForClient[zettelv1.RelayEditorResponse] {
	t.Helper()
	stream, err := h.Client.RelayEditor(testStreamContext(t), connect.NewRequest(req))
	if err != nil {
		t.Fatalf("RelayEditor: %v", err)
	}
	if !stream.Receive() || stream.Msg().GetAttached() == nil {
		t.Fatalf("first frame = %v (%v), want attached", stream.Msg(), stream.Err())
	}
	return stream
}

// nextEmacsPush answers STREAM's next frame that is none of a daemon's own
// standings, which an Emacs stream replays in no order a test names.
func nextEmacsPush(t *testing.T, stream *connect.ServerStreamForClient[zettelv1.WatchDaemonResponse]) *zettelv1.WatchDaemonResponse {
	t.Helper()
	for stream.Receive() {
		switch stream.Msg().GetPush().(type) {
		case *zettelv1.WatchDaemonResponse_FaultsStanding, *zettelv1.WatchDaemonResponse_PersistentWifi:
			continue
		}
		return stream.Msg()
	}
	t.Fatalf("the stream ended before its next push: %v", stream.Err())
	return nil
}

// eventPushes is one push of every arm that crosses a relay.
func eventPushes() map[string]*zettelv1.WatchDaemonResponse {
	return map[string]*zettelv1.WatchDaemonResponse{
		"mutation_progress":        {Push: &zettelv1.WatchDaemonResponse_MutationProgress{MutationProgress: &zettelv1.WorkspaceMutationProgress{OpId: "op-1"}}},
		"notification_clicked":     {Push: &zettelv1.WatchDaemonResponse_NotificationClicked{NotificationClicked: &zettelv1.DaemonWorkspaceNotificationClicked{Workspace: ref()}}},
		"select_requested":         {Push: &zettelv1.WatchDaemonResponse_SelectRequested{SelectRequested: &zettelv1.DaemonWorkspaceSelectRequested{Workspace: ref()}}},
		"evaluate":                 {Push: &zettelv1.WatchDaemonResponse_Evaluate{Evaluate: &zettelv1.DaemonEvaluate{Workspace: ref(), Text: "(+ 1 2)"}}},
		"new_thread_requested":     {Push: &zettelv1.WatchDaemonResponse_NewThreadRequested{NewThreadRequested: &zettelv1.DaemonNewThreadRequested{}}},
		"project_created":          {Push: &zettelv1.WatchDaemonResponse_ProjectCreated{ProjectCreated: &zettelv1.DaemonProjectCreated{}}},
		"add_repository_requested": {Push: &zettelv1.WatchDaemonResponse_AddRepositoryRequested{AddRepositoryRequested: &zettelv1.DaemonAddRepositoryRequested{}}},
	}
}

// ---- the editor on every live daemon ----

func TestAnEmacsStandsOnEveryOtherLiveDaemon(t *testing.T) {
	// Arrange
	peer, _ := liveDaemon(t, "daemon-peer")

	// Act
	holderWith(t, peer, emacsOf(focusedEditor(), 77))

	// Assert: its focus, its process and its reach's slot all live there.
	if !peer.Banners.Focus().Focused() {
		t.Error("the peer reads Emacs as unfocused, want the focus it connected with")
	}
	if got := peer.Emacs.all(); !slices.Equal(got, []string{"attach:77"}) {
		t.Errorf("the peer measures %v, want Emacs's pid 77", got)
	}
	if _, stands := peer.Sidebar.heldRecencyReach(); !stands {
		t.Error("the peer has no recency reach to report, want the editor's")
	}
}

func TestARecencyReachIsTakenByADaemonTheEditorIsRelayedTo(t *testing.T) {
	// Arrange
	peer, _ := liveDaemon(t, "daemon-peer")
	holderWith(t, peer, emacsOf(unfocusedEditor(), 77))

	// Act
	resp, err := peer.Client.ReportRecencyReach(context.Background(), connect.NewRequest(&zettelv1.ReportRecencyReachRequest{}))

	// Assert
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("ReportRecencyReach = (%v, %v), want success with no stream of Emacs's own there", resp, err)
	}
}

func TestASuccessorThatJoinsIsToldOfTheEditorAlreadyHere(t *testing.T) {
	// Arrange
	holder, log := liveDaemon(t, "daemon-holder")
	dialEmacsDaemon(t, holder, testStreamContext(t), &zettelv1.WatchDaemonRequest{Client: &zettelv1.WatchDaemonRequest_Emacs{Emacs: emacsOf(focusedEditor(), 77)}})
	successor, _ := liveDaemon(t, "daemon-successor", "daemon-holder")
	holder.Peers.set(hostOf(t, successor))

	// Act
	holder.Server.(*server).RelayEditors()

	// Assert: known as soon as the call answers.
	if !successor.Banners.Focus().Focused() {
		t.Fatal("the successor does not know the editor once the handover goes on")
	}
	if errs := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: "error"}); len(errs) != 0 {
		t.Fatalf("errors = %+v, want none", errs)
	}
}

func TestADaemonThatNeverStandsTheEditorHoldsNoHandover(t *testing.T) {
	cases := []struct {
		name string
		peer func(t *testing.T) string
		// message is the record the relay's end leaves.
		message string
	}{
		{name: "one that no longer runs", peer: goneAddress, message: "the daemon the editor was to stand on no longer runs"},
		{name: "one that drops the relay", peer: func(t *testing.T) string {
			return brokenDaemon(t, func(http.ResponseWriter) { panic(http.ErrAbortHandler) })
		}, message: relayBroke},
		{name: "one of a build with no relay", peer: olderBuild, message: predatesTheRelay},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			holder, log := liveDaemon(t, "daemon-holder")
			dialEmacsDaemon(t, holder, testStreamContext(t), emacsDaemonRequest)
			holder.Peers.set(tc.peer(t))

			// Act
			holder.Server.(*server).RelayEditors()

			// Assert: the relay's end answered it, not the bound.
			awaitRelayRecord(t, log, tc.message)
			if _, late := dlog.FindRecord(log.Records(), dlog.RecordQuery{Operation: opEditorRelay, Message: editorNotStoodYet}); late {
				t.Fatal("the handover waited out its bound for a relay that had already ended")
			}
		})
	}
}

// editorNotStoodYet is the record of a daemon that outlasted the handover's
// wait for it.
const editorNotStoodYet = "another daemon has not stood the editor within the bound; the handover goes on, and that daemon has no editor until it does"

// hangingRelay gives H an Emacs whose relay to TARGET never settles.
func hangingRelay(h *harness, target string) {
	emacsRelayedTo(h, &editorRelay{target: target, settled: make(chan struct{})})
}

// emacsRelayedTo gives H an Emacs whose relays are RELAYS, each to a daemon
// that runs.
func emacsRelayedTo(h *harness, relays ...*editorRelay) {
	w := emacsWatcher(h.Server.(*server))
	w.relaying = map[string]*editorRelay{}
	targets := make([]string, 0, len(relays))
	for _, relay := range relays {
		w.relaying[relay.target] = relay
		targets = append(targets, relay.target)
	}
	h.Peers.set(targets...)
}

func TestOnlyADaemonThatStandsNoEditorWithinTheBoundIsRecorded(t *testing.T) {
	// Arrange: daemons that settled, read after the one that hangs ran the
	// bound out. Eight of them, since a select picks a ready case at random.
	h, log := liveDaemon(t, "daemon-holder")
	waits := clocktest.NewFake(t, time.Unix(0, 0))
	waits.ExpireWhen(clocktest.WaitsOf(editorStandBound))
	h.Server.(*server).waits = waits
	relays := []*editorRelay{{target: "hangs:1", settled: make(chan struct{})}}
	for i := range 8 {
		relay := &editorRelay{target: fmt.Sprintf("stands:%d", i), settled: make(chan struct{})}
		relay.settle()
		relays = append(relays, relay)
	}
	emacsRelayedTo(h, relays...)

	// Act
	h.Server.(*server).RelayEditors()

	// Assert
	errs := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: "error"})
	if len(errs) != 1 || errs[0].Message != editorNotStoodYet || errs[0].Context["target"] != "hangs:1" || errs[0].Context["bound"] != editorStandBound.String() {
		t.Fatalf("errors = %+v, want one, naming the daemon that stood no editor and the bound", errs)
	}
}

func TestADaemonThatStandsDownWaitsForNoEditorToStand(t *testing.T) {
	// Arrange
	h, log := liveDaemon(t, "daemon-holder")
	hangingRelay(h, "h:1")
	if err := h.Server.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Act
	h.Server.(*server).RelayEditors()

	// Assert
	awaitRelayRecord(t, log, "this daemon's streams ended before another daemon stood the editor")
	if errs := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: "error"}); len(errs) != 0 {
		t.Fatalf("errors = %+v, want none for a daemon that stands down", errs)
	}
}

func TestADaemonThatLostTheEditorIsStoodItAgain(t *testing.T) {
	cases := []struct {
		name   string
		report func(t *testing.T, h *harness)
		// has says whether PEER holds what the report said.
		has func(peer *harness) bool
	}{
		{name: "a focus report", report: func(t *testing.T, h *harness) {
			if _, err := reportFocus(t, h, focusedEditor()); err != nil {
				t.Fatalf("ReportEditorFocus: %v", err)
			}
		}, has: func(peer *harness) bool { return peer.Banners.Focus().Focused() }},
		{name: "a recency reach", report: func(t *testing.T, h *harness) {
			if _, err := reportRecencyReach(t, h, olderReach("a", 1)); err != nil {
				t.Fatalf("ReportRecencyReach: %v", err)
			}
		}, has: func(peer *harness) bool {
			reach, _ := peer.Sidebar.heldRecencyReach()
			return reach["a"].GetOlder().GetPresses() == 1
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the peer runs, and the editor stands there by no relay.
			holder, _ := liveDaemon(t, "daemon-holder")
			dialEmacsDaemon(t, holder, testStreamContext(t), emacsDaemonRequest)
			peer, _ := liveDaemon(t, "daemon-peer")
			holder.Peers.set(hostOf(t, peer))

			// Act
			tc.report(t, holder)

			// Assert: the relay the report opened is settled once it carried it.
			for _, relay := range openRelays(holder) {
				<-relay.settled
			}
			if !tc.has(peer) {
				t.Fatal("the daemon that had no editor never took the report")
			}
		})
	}
}

// openRelays is every relay H's Emacs streams hold now.
func openRelays(h *harness) []*editorRelay {
	s := h.Server.(*server)
	s.mu.Lock()
	defer s.mu.Unlock()
	var open []*editorRelay
	for w := range s.daemonWatchers {
		for _, relay := range w.relaying {
			open = append(open, relay)
		}
	}
	return open
}

func TestAnEditorIsRelayedOnceToEachDaemon(t *testing.T) {
	// Arrange
	peer, _ := liveDaemon(t, "daemon-peer")
	holder, _, _ := holderWith(t, peer, emacsOf(unfocusedEditor(), 77))

	// Act
	holder.Server.(*server).RelayEditors()

	// Assert
	s := peer.Server.(*server)
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := len(s.daemonWatchers); n != 1 {
		t.Fatalf("%d streams stand the editor on the peer, want the one", n)
	}
}

func TestARelayEndsWithTheEmacsStreamItServes(t *testing.T) {
	// Arrange
	peer, _ := liveDaemon(t, "daemon-peer")
	peer.Emacs.released = make(chan struct{}, 1)
	holder, log := liveDaemon(t, "daemon-holder")
	holder.Peers.set(hostOf(t, peer))
	ctx, cancel := context.WithCancel(context.Background())
	dialEmacsDaemon(t, holder, ctx, &zettelv1.WatchDaemonRequest{Client: &zettelv1.WatchDaemonRequest_Emacs{Emacs: emacsOf(focusedEditor(), 77)}})
	awaitRelayRecord(t, log, standsElsewhere)

	// Act
	cancel()

	// Assert
	<-peer.Emacs.released
	if peer.Banners.Focus().Focused() {
		t.Fatal("the peer still reads the departed Emacs as focused")
	}
	awaitRelayRecord(t, log, "the editor's stream ended here, and its relay with it")
}

func TestARelayedStreamIsNoneOfThisDaemonsOwnToReload(t *testing.T) {
	// Arrange
	peer, _ := liveDaemon(t, "daemon-peer")
	relayedStream(t, peer, relayRequest("daemon-holder"))
	s := peer.Server.(*server)

	// Act
	builds, reached := s.EmacsBuilds(), s.PushReloadWebhost("Web2")

	// Assert
	if len(builds) != 0 || reached != 0 {
		t.Fatalf("(builds %v, web host reloads %d), want the holder's alone to reload", builds, reached)
	}
}

func TestTheStandDownAnnouncementWaitsForNoRelay(t *testing.T) {
	// Arrange: the holder never reads its relay.
	peer, _ := liveDaemon(t, "daemon-peer")
	relayedStream(t, peer, relayRequest("daemon-holder"))

	// Act: answers only once every stream it waits for has taken it.
	peer.Server.ShutdownAnnounced(&zettelv1.DaemonShutdownAnnounced{MintedAtMs: 7})

	// Assert
	for _, w := range peer.Server.(*server).snapshotDaemonWatchers() {
		select {
		case <-w.sent:
		default:
			t.Fatal("the relay still holds the announcement back")
		}
	}
}

// ---- events ----

func TestEveryEventOfAnotherDaemonReachesEmacsOnItsOneStream(t *testing.T) {
	for arm, push := range eventPushes() {
		t.Run(arm, func(t *testing.T) {
			// Arrange
			peer, _ := liveDaemon(t, "daemon-peer")
			_, _, stream := holderWith(t, peer, emacsOf(unfocusedEditor(), 77))

			// Act
			reached := peer.Server.(*server).pushToEditors(push, everyEditor, nil)

			// Assert
			if got := nextEmacsPush(t, stream); reached != 1 || !proto.Equal(got, push) {
				t.Fatalf("(reached %d) Emacs was told %v, want %v", reached, got, push)
			}
		})
	}
}

func TestAPushThatIsNoEventNeverCrossesARelay(t *testing.T) {
	// Arrange
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("a statement of one daemon's own crossed to another's Emacs stream")
		}
	}()

	// Act
	relayedPush(reloadPush())
}

func TestCarriedPushAnswersFalseForAFrameThatIsNoEvent(t *testing.T) {
	for name, frame := range map[string]*zettelv1.RelayEditorResponse{
		"attached":                        {Push: &zettelv1.RelayEditorResponse_Attached{Attached: &zettelv1.RelayEditorAttached{}}},
		"ending":                          relayEnding(),
		"an arm this build does not name": {},
	} {
		t.Run(name, func(t *testing.T) {
			// Act
			push, ok := carriedPush(frame)

			// Assert
			if ok || push != nil {
				t.Fatalf("carriedPush = (%v, %v), want nothing", push, ok)
			}
		})
	}
}

func TestAFrameThisBuildDoesNotNameIsRecordedAndTheRelayStands(t *testing.T) {
	// Arrange
	h, log := liveDaemon(t, "daemon-holder")
	sink := &editorRelaySink{s: h.Server.(*server), fields: dlog.Context{"target": "h:1"}}

	// Act
	err := sink.Send(&zettelv1.RelayEditorResponse{})

	// Assert
	if err != nil {
		t.Fatalf("Send = %v, want the relay kept", err)
	}
	logged := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: "error", Operation: opEditorRelay})
	if len(logged) != 1 || logged[0].Context["target"] != "h:1" {
		t.Fatalf("records = %+v, want one ERROR naming the daemon", logged)
	}
}

func TestAnEventForAStreamThatEndedIsNoLongerCounted(t *testing.T) {
	// Arrange: a relay's event waits on a stream whose client left.
	h, _ := liveDaemon(t, "daemon-holder")
	s := h.Server.(*server)
	s.addressedPushes = &inflight.Tracker{}
	w := emacsWatcher(s)
	sink := &editorRelaySink{s: s, w: w}
	if err := sink.Send(&zettelv1.RelayEditorResponse{Push: &zettelv1.RelayEditorResponse_Evaluate{Evaluate: &zettelv1.DaemonEvaluate{}}}); err != nil {
		t.Fatalf("Send = %v, want the event queued", err)
	}
	queued := s.addressedPushes.InFlight()

	// Act
	s.removeDaemonWatcher(w)

	// Assert
	if queued != 1 || s.addressedPushes.InFlight() != 0 {
		t.Fatalf("counted (while queued %d, after the stream ended %d), want (1, 0)", queued, s.addressedPushes.InFlight())
	}
}

// ---- which stream stands ----

func TestANewerDaemonsStreamTakesTheEditorOver(t *testing.T) {
	// Arrange: Emacs's own stream stands on the elder, with a push unread.
	elder, log := liveDaemon(t, "daemon-elder")
	s := elder.Server.(*server)
	own := dialEmacsDaemon(t, elder, testStreamContext(t), emacsDaemonRequest)
	s.MutationProgress(&zettelv1.WorkspaceMutationProgress{OpId: "before"})

	// Act: Emacs dialed the successor, which stands it on the elder.
	relay := relayedStream(t, elder, relayRequest("daemon-successor", "daemon-elder"))
	awaitRelayRecord(t, log, "an Emacs stream was superseded; it ends once it has written what it was owed")
	s.MutationProgress(&zettelv1.WorkspaceMutationProgress{OpId: "after"})

	// Assert: each event is told once, on the stream that stood as it came.
	if got := nextEmacsPush(t, own); got.GetMutationProgress().GetOpId() != "before" {
		t.Fatalf("the older stream was told %v, want what it was already owed", got)
	}
	if got := nextEmacsPush(t, own); got.GetEnding() == nil {
		t.Fatalf("the older stream was told %v, want its ending", got)
	}
	if own.Receive() {
		t.Fatalf("the older stream went on after its ending: %v", own.Msg())
	}
	if !relay.Receive() || relay.Msg().GetMutationProgress().GetOpId() != "after" {
		t.Fatalf("the newer stream was told %v (%v), want the event after it and nothing before", relay.Msg(), relay.Err())
	}
}

func TestASupersededStreamIsLetGoOnlyOnceTheEditorsFactsStandOnTheNewerOne(t *testing.T) {
	// Arrange: the fact attached last is the measured Emacs.
	h, _ := liveDaemon(t, "daemon-here", "daemon-elder")
	relayedStream(t, h, relayRequest("daemon-elder"))
	s := h.Server.(*server)
	older := onlyWatcher(t, s)
	letGo := false
	h.Emacs.attaching = func() {
		select {
		case <-older.moved:
			letGo = true
		default:
		}
	}
	w := newEditorWatcher(testStreamContext(t), func() {}, testEditorInstance(), &zettelv1.EditorProcess{Pid: 77}, editorHolder{instance: "daemon-here", elders: []string{"daemon-elder"}})
	s.addDaemonWatcher(w)

	// Act
	release, stands := s.attachEditor(w, false)

	// Assert
	if !stands {
		t.Fatal("the newer stream gave way, want it standing")
	}
	defer release()
	if letGo {
		t.Error("the older stream was let go before the newer one held the editor's facts")
	}
	select {
	case <-older.moved:
	default:
		t.Error("the older stream was never let go")
	}
}

// onlyWatcher is the one stream standing on S.
func onlyWatcher(t *testing.T, s *server) *daemonWatcher {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.daemonWatchers) != 1 {
		t.Fatalf("%d streams stand, want one", len(s.daemonWatchers))
	}
	for w := range s.daemonWatchers {
		return w
	}
	return nil
}

func TestAnOlderDaemonsRelayGivesWayToTheNewerStreamStanding(t *testing.T) {
	cases := []struct {
		name  string
		stand func(t *testing.T, h *harness)
	}{
		{name: "Emacs's own stream", stand: func(t *testing.T, h *harness) {
			dialEmacsDaemon(t, h, testStreamContext(t), &zettelv1.WatchDaemonRequest{Client: &zettelv1.WatchDaemonRequest_Emacs{Emacs: emacsOf(focusedEditor(), 77)}})
		}},
		{name: "a newer daemon's relay", stand: func(t *testing.T, h *harness) {
			req := relayRequest("daemon-newest", "daemon-elder", "daemon-here")
			req.Focus = focusedEditor()
			relayedStream(t, h, req)
		}},
		{name: "the relay of a later stream of the same daemon", stand: func(t *testing.T, h *harness) {
			req := relayRequest("daemon-elder")
			req.Holder.Stream, req.Focus = 2, focusedEditor()
			relayedStream(t, h, req)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h, _ := liveDaemon(t, "daemon-here", "daemon-elder")
			tc.stand(t, h)

			// Act
			relay, err := h.Client.RelayEditor(testStreamContext(t), connect.NewRequest(relayRequest("daemon-elder")))

			// Assert
			if err != nil || !relay.Receive() || relay.Msg().GetEnding() == nil {
				t.Fatalf("the elder's relay was told %v (%v), want only its ending", relay.Msg(), err)
			}
			if relay.Receive() {
				t.Fatalf("the elder's relay went on: %v", relay.Msg())
			}
			if !h.Banners.Focus().Focused() {
				t.Fatal("the elder's relay took the focus of the stream that stands")
			}
		})
	}
}

func TestARelayOfALaterStreamOfTheSameDaemonTakesTheEditorOver(t *testing.T) {
	// Arrange: Emacs reconnected to the holder, whose earlier relay still stands.
	h, _ := liveDaemon(t, "daemon-here")
	earlier := relayedStream(t, h, relayRequest("daemon-holder"))
	req := relayRequest("daemon-holder")
	req.Holder.Stream = 2

	// Act
	later := relayedStream(t, h, req)
	h.Server.(*server).MutationProgress(&zettelv1.WorkspaceMutationProgress{OpId: "op-1"})

	// Assert
	if !later.Receive() || later.Msg().GetMutationProgress().GetOpId() != "op-1" {
		t.Fatalf("the later relay was told %v (%v), want the event", later.Msg(), later.Err())
	}
	if !earlier.Receive() || earlier.Msg().GetEnding() == nil {
		t.Fatalf("the earlier relay was told %v (%v), want only its ending", earlier.Msg(), earlier.Err())
	}
}

func TestEmacsesOwnStreamGivesWayToANewerDaemonsRelay(t *testing.T) {
	// Arrange: a reconnect that reached the elder after the successor stood.
	h, _ := liveDaemon(t, "daemon-elder")
	relayedStream(t, h, relayRequest("daemon-successor", "daemon-elder"))

	// Act
	own := dialUnjudged(t, h)

	// Assert
	if !own.Receive() || own.Msg().GetEnding() == nil {
		t.Fatalf("Emacs's stream was told %v (%v), want only its ending", own.Msg(), own.Err())
	}
}

// dialUnjudged opens the test Emacs's stream without reading its first frame.
func dialUnjudged(t *testing.T, h *harness) *connect.ServerStreamForClient[zettelv1.WatchDaemonResponse] {
	t.Helper()
	stream, err := h.Client.WatchDaemon(testStreamContext(t), connect.NewRequest(emacsDaemonRequest))
	if err != nil {
		t.Fatalf("WatchDaemon: %v", err)
	}
	return stream
}

func TestTwoStreamsAnEmacsOpenedHereItselfBothStand(t *testing.T) {
	// Arrange
	h, _ := liveDaemon(t, "daemon-here")
	first := dialEmacsDaemon(t, h, testStreamContext(t), emacsDaemonRequest)
	second := dialEmacsDaemon(t, h, testStreamContext(t), emacsDaemonRequest)

	// Act
	h.Server.(*server).MutationProgress(&zettelv1.WorkspaceMutationProgress{OpId: "op-1"})

	// Assert
	for _, stream := range []*connect.ServerStreamForClient[zettelv1.WatchDaemonResponse]{first, second} {
		if got := nextEmacsPush(t, stream); got.GetMutationProgress().GetOpId() != "op-1" {
			t.Fatalf("a stream was told %v, want the event", got)
		}
	}
}

func TestAnotherEmacsStandsBesideTheRelayedOne(t *testing.T) {
	// Arrange
	h, _ := liveDaemon(t, "daemon-here")
	other := relayRequest("daemon-holder")
	other.Editor = &zettelv1.EditorInstance{Value: "another-emacs"}
	relay := relayedStream(t, h, other)
	dialEmacsDaemon(t, h, testStreamContext(t), emacsDaemonRequest)

	// Act
	h.Server.(*server).MutationProgress(&zettelv1.WorkspaceMutationProgress{OpId: "op-1"})

	// Assert
	if !relay.Receive() || relay.Msg().GetMutationProgress().GetOpId() != "op-1" {
		t.Fatalf("the other Emacs was told %v (%v), want its stream untouched", relay.Msg(), relay.Err())
	}
}

func TestAStreamWithOldElispTakesNothingFromTheRelayStanding(t *testing.T) {
	// Arrange
	h, _ := liveDaemon(t, "daemon-here", "daemon-elder")
	h.Deployer.staleElisp = map[string]bool{"elisp-test": true}
	relay := relayedStream(t, h, relayRequest("daemon-elder"))

	// Act: Emacs dials with elisp it must reload first.
	stale := dialUnjudged(t, h)
	for stale.Receive() {
	}
	h.Server.(*server).MutationProgress(&zettelv1.WorkspaceMutationProgress{OpId: "op-1"})

	// Assert
	if !relay.Receive() || relay.Msg().GetMutationProgress().GetOpId() != "op-1" {
		t.Fatalf("the relay was told %v (%v), want it still standing the editor", relay.Msg(), relay.Err())
	}
}

func TestAnEditorMovingOverFromAnOlderDaemonHasItsElispDecidedHere(t *testing.T) {
	// Arrange: the older daemon still holds the editor, so a deploy here finds
	// none of its own.
	h, _ := liveDaemon(t, "daemon-here", "daemon-elder")
	h.Deployer.staleElisp = map[string]bool{"elisp-test": true}
	relayedStream(t, h, relayRequest("daemon-elder"))
	if own := h.Server.(*server).EmacsBuilds(); len(own) != 0 {
		t.Fatalf("EmacsBuilds = %+v, want none: the editor's stream is the older daemon's", own)
	}

	// Act: told at the yield, Emacs dials here with the elisp it has loaded.
	last, err := lastFrameBeforeEnd(dialUnjudged(t, h))

	// Assert
	if err != nil || last.GetReloadElisp().GetBuild() != freshElisp {
		t.Fatalf("last frame = %v (%v), want the reload to the checkout's elisp", last, err)
	}
}

func TestASupersededStreamStillWritesWhatCrossedToIt(t *testing.T) {
	// Arrange: Emacs's stream on the elder takes a third daemon's events.
	third, _ := liveDaemon(t, "daemon-third")
	elder, _, own := holderWith(t, third, emacsOf(unfocusedEditor(), 77))
	third.Server.(*server).MutationProgress(&zettelv1.WorkspaceMutationProgress{OpId: "crossing"})

	// Act: the successor stands Emacs on both, the elder first.
	relayedStream(t, elder, relayRequest("daemon-successor", "daemon-holder", "daemon-third"))
	relayedStream(t, third, relayRequest("daemon-successor", "daemon-holder", "daemon-third"))

	// Assert
	if got := nextEmacsPush(t, own); got.GetMutationProgress().GetOpId() != "crossing" {
		t.Fatalf("the superseded stream was told %v, want the event that was crossing", got)
	}
	if got := nextEmacsPush(t, own); got.GetEnding() == nil {
		t.Fatalf("the superseded stream was told %v, want its ending last", got)
	}
}

func TestAnEvaluationOutlivesTheMoveOfTheStreamItWasPushedOn(t *testing.T) {
	// Arrange
	h := newHarness(t)
	push, from, answers := evaluating(t, h, "(sleep-for 60)")
	s := h.Server.(*server)
	to := &daemonWatcher{sent: make(chan struct{}), elisp: newEditorQueue(), emacs: true}
	s.addDaemonWatcher(to)
	s.evals.editorMoved(from, to)

	// Act: the older stream ends, then Emacs answers.
	s.removeDaemonWatcher(from)
	if _, err := h.Client.AnswerEditorEvaluation(context.Background(), connect.NewRequest(&zettelv1.AnswerEditorEvaluationRequest{
		Workspace: ref(), Token: push.GetToken(),
		Outcome: &zettelv1.EditorEvaluationOutcome{Outcome: &zettelv1.EditorEvaluationOutcome_Value{Value: &zettelv1.EditorEvaluationValue{Printed: "nil"}}},
	})); err != nil {
		t.Fatalf("AnswerEditorEvaluation: %v", err)
	}

	// Assert
	if resp := <-answers; resp.Msg.GetSuccess().GetOutcome().GetValue().GetPrinted() != "nil" {
		t.Fatalf("EvaluateInEditor = %v, want the answer Emacs gave after its stream moved", resp)
	}
}

func TestAnEvaluationEndsWithTheStreamItMovedTo(t *testing.T) {
	// Arrange
	h := newHarness(t)
	_, from, answers := evaluating(t, h, "(sleep-for 60)")
	s := h.Server.(*server)
	to := &daemonWatcher{sent: make(chan struct{}), elisp: newEditorQueue(), emacs: true}
	s.addDaemonWatcher(to)
	s.evals.editorMoved(from, to)
	s.removeDaemonWatcher(from)

	// Act
	s.removeDaemonWatcher(to)

	// Assert
	if resp := <-answers; resp.Msg.GetError().GetNoEditor() == nil {
		t.Fatalf("EvaluateInEditor = %v, want no_editor", resp)
	}
}

// ---- the latest progress ----

func TestAnEmacsThatWasNotHereIsToldTheLatestProgress(t *testing.T) {
	// Arrange
	h, _ := liveDaemon(t, "daemon-here")
	h.Server.(*server).MutationProgress(&zettelv1.WorkspaceMutationProgress{OpId: "op-1"})

	// Act
	stream := dialEmacsDaemon(t, h, testStreamContext(t), emacsDaemonRequest)

	// Assert
	if got := nextEmacsPush(t, stream); got.GetMutationProgress().GetOpId() != "op-1" {
		t.Fatalf("Emacs was told %v, want the latest progress", got)
	}
}

func TestAnEmacsWhoseStreamOnlyMovedIsNotToldTheLatestProgressAgain(t *testing.T) {
	// Arrange
	h, _ := liveDaemon(t, "daemon-elder")
	s := h.Server.(*server)
	dialEmacsDaemon(t, h, testStreamContext(t), emacsDaemonRequest)
	s.MutationProgress(&zettelv1.WorkspaceMutationProgress{OpId: "op-1"})

	// Act
	relay := relayedStream(t, h, relayRequest("daemon-successor", "daemon-elder"))
	s.MutationProgress(&zettelv1.WorkspaceMutationProgress{OpId: "op-2"})

	// Assert
	if !relay.Receive() || relay.Msg().GetMutationProgress().GetOpId() != "op-2" {
		t.Fatalf("the relay was told %v (%v), want only what came after the move", relay.Msg(), relay.Err())
	}
}

// ---- the promotion ----

func TestEmacsIsToldToDialTheSuccessorOnceItAccepts(t *testing.T) {
	cases := []struct {
		name string
		// connectAfter dials Emacs once the editors were told.
		connectAfter bool
	}{
		{name: "an Emacs already here"},
		{name: "an Emacs that connects later", connectAfter: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h, _ := liveDaemon(t, "daemon-elder")
			var stream *connect.ServerStreamForClient[zettelv1.WatchDaemonResponse]
			dial := func() { stream = dialEmacsDaemon(t, h, testStreamContext(t), emacsDaemonRequest) }
			if !tc.connectAfter {
				dial()
			}

			// Act
			h.Server.MoveEditorsToSuccessor()
			if tc.connectAfter {
				dial()
			}

			// Assert
			if got := nextEmacsPush(t, stream); got.GetSuccessorAccepting() == nil {
				t.Fatalf("Emacs was told %v, want successor_accepting", got)
			}
			h.Server.(*server).MutationProgress(&zettelv1.WorkspaceMutationProgress{OpId: "op-1"})
			if got := nextEmacsPush(t, stream); got.GetMutationProgress() == nil {
				t.Fatalf("Emacs was then told %v, want successor_accepting told once", got)
			}
		})
	}
}

func TestTheMoveIsNotToldThroughARelay(t *testing.T) {
	// Arrange: Emacs's own stream stands on another daemon already.
	h, _ := liveDaemon(t, "daemon-elder")
	relay := relayedStream(t, h, relayRequest("daemon-successor", "daemon-elder"))

	// Act: a push of the move onto a relay would panic (relayedPush).
	h.Server.MoveEditorsToSuccessor()
	h.Server.(*server).MutationProgress(&zettelv1.WorkspaceMutationProgress{OpId: "op-1"})

	// Assert
	if !relay.Receive() || relay.Msg().GetMutationProgress().GetOpId() != "op-1" {
		t.Fatalf("the relay was told %v (%v), want the event alone", relay.Msg(), relay.Err())
	}
}

// ---- a push that cannot be written ----

// scriptedSink takes frames until the one numbered FAILS_AT, counted from 1,
// which it refuses; zero refuses none.
type scriptedSink[R any] struct {
	failsAt int
	taken   []*R
}

func (s *scriptedSink[R]) Send(frame *R) error {
	if s.failsAt == len(s.taken)+1 {
		return errors.New("the stream is gone")
	}
	s.taken = append(s.taken, frame)
	return nil
}

func TestARelayWhoseHolderLeftIsRecorded(t *testing.T) {
	cases := []struct {
		name    string
		failsAt int
		// level and message are the record the failed write leaves.
		level, message string
	}{
		{name: "before it was told the editor stands", failsAt: 1, level: "info",
			message: "the daemon holding the editor's stream went away before it was told the editor stands here"},
		{name: "with a push unwritten", failsAt: 2, level: "error",
			message: "the daemon holding the editor's stream went away with a push unwritten; the push did not reach the editor"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a push waits for the editor as it stands.
			h, log := liveDaemon(t, "daemon-peer")
			s := h.Server.(*server)
			s.MutationProgress(&zettelv1.WorkspaceMutationProgress{OpId: "op-1"})

			// Act
			err := s.relayEditor(context.Background(), relayRequest("daemon-holder"), &scriptedSink[zettelv1.RelayEditorResponse]{failsAt: tc.failsAt})

			// Assert
			record, recorded := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: tc.level, Operation: opEditorRelay, Message: tc.message})
			if err != nil || !recorded || record.Context["holder"] != "daemon-holder" {
				t.Fatalf("(relayEditor = %v) records = %+v, want one %s naming the holder", err, log.Records(), tc.level)
			}
		})
	}
}

func TestASupersededStreamWhoseEmacsLeftSendsNoEnding(t *testing.T) {
	left := errors.New("the stream is gone")
	cases := []struct {
		name string
		// arrange readies W, whose relays still cross when crossing is set.
		crossing bool
		arrange  func(w *daemonWatcher)
	}{
		{name: "its context ended while a relay was crossing", crossing: true, arrange: func(w *daemonWatcher) { w.cancel() }},
		{name: "a push that was crossing cannot be written", crossing: true, arrange: func(w *daemonWatcher) {
			w.elisp.put(addressedPush{push: reloadPush(), sent: func() {}})
		}},
		{name: "a push it was owed cannot be written", arrange: func(w *daemonWatcher) {
			w.elisp.put(addressedPush{push: reloadPush(), sent: func() {}})
			// Its signal is gone, so only the drain finds it.
			<-w.elisp.ready
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h, _ := liveDaemon(t, "daemon-here")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w := newEditorWatcher(ctx, cancel, testEditorInstance(), nil, editorHolder{})
			if tc.crossing {
				w.relays.Add(1)
				defer w.relays.Done()
			}
			tc.arrange(w)
			out := &scriptedSink[zettelv1.RelayEditorResponse]{}

			// Act
			err := endMoved(h.Server.(*server), w, "RelayEditor", out, relayEnding(), func(addressedPush) error { return left })

			// Assert
			if err != nil || len(out.taken) != 0 {
				t.Fatalf("(endMoved = %v) sent %v, want nothing to a client that left", err, out.taken)
			}
		})
	}
}

// ---- a relay that ends ----

func TestARelayThatBreaksIsRecorded(t *testing.T) {
	// Arrange: a daemon that takes the relay and drops it with no ending.
	broken := brokenDaemon(t, func(w http.ResponseWriter) { panic(http.ErrAbortHandler) })
	holder, log := liveDaemon(t, "daemon-holder")
	holder.Peers.set(broken)

	// Act
	dialEmacsDaemon(t, holder, testStreamContext(t), emacsDaemonRequest)

	// Assert
	record := awaitRelayRecord(t, log, relayBroke)
	if record.Level != "error" || record.Context["target"] != broken || record.Context["cause"] == "" {
		t.Fatalf("record = %+v, want an ERROR naming the daemon and the cause", record)
	}
}

func TestARelayThatClosesWithNoPlannedEndingIsRecorded(t *testing.T) {
	// Arrange: a stream that ends cleanly having said nothing.
	silent := brokenDaemon(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/connect+proto")
		// The end-of-stream envelope, with no error in it.
		_, _ = w.Write([]byte{2, 0, 0, 0, 2, '{', '}'})
	})
	holder, log := liveDaemon(t, "daemon-holder")
	holder.Peers.set(silent)

	// Act
	dialEmacsDaemon(t, holder, testStreamContext(t), emacsDaemonRequest)

	// Assert
	if record := awaitRelayRecord(t, log, relayBroke); record.Context["cause"] != "the relay closed with no planned ending" {
		t.Fatalf("record = %+v, want the missing ending named", record)
	}
}

// brokenDaemon is the address of a daemon that answers every call with ANSWER.
func brokenDaemon(t *testing.T, answer func(http.ResponseWriter)) string {
	t.Helper()
	daemon := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { answer(w) }))
	daemon.Config.Handler = H2C(daemon.Config.Handler, dlog.Nowhere())
	daemon.Start()
	t.Cleanup(daemon.Close)
	return strings.TrimPrefix(daemon.URL, "http://")
}

func TestADaemonThatNoLongerRunsBreaksNoRelay(t *testing.T) {
	// Arrange
	holder, log := liveDaemon(t, "daemon-holder")
	holder.Peers.set(goneAddress(t))

	// Act
	dialEmacsDaemon(t, holder, testStreamContext(t), emacsDaemonRequest)

	// Assert
	awaitRelayRecord(t, log, "the daemon the editor was to stand on no longer runs")
	if errs := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: "error"}); len(errs) != 0 {
		t.Fatalf("errors = %+v, want none for a daemon that ended", errs)
	}
}

// predatesTheRelay is the record of a daemon whose build has no relay.
const predatesTheRelay = "a daemon of an older build has no relay to stand the editor by; it goes on without one"

// olderBuild is the address of a daemon whose build has none of the relay's
// endpoints: its mux answers each as any path it does not know.
func olderBuild(t *testing.T) string {
	t.Helper()
	return brokenDaemon(t, func(w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) })
}

func TestADaemonOfABuildWithNoRelayBreaksNone(t *testing.T) {
	// Arrange
	holder, log := liveDaemon(t, "daemon-holder")
	older := olderBuild(t)
	holder.Peers.set(older)

	// Act
	dialEmacsDaemon(t, holder, testStreamContext(t), emacsDaemonRequest)

	// Assert
	if record := awaitRelayRecord(t, log, predatesTheRelay); record.Level != "info" || record.Context["target"] != older {
		t.Fatalf("record = %+v, want an INFO naming the daemon", record)
	}
	if errs := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: "error"}); len(errs) != 0 {
		t.Fatalf("errors = %+v, want none for a build that knows no relay", errs)
	}
}

// goneAddress is an address no daemon listens on.
func goneAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

func TestADaemonThatStandsDownEndsItsRelayAsPlanned(t *testing.T) {
	// Arrange
	peer, _ := liveDaemon(t, "daemon-peer")
	holder, log, _ := holderWith(t, peer, emacsOf(unfocusedEditor(), 77))

	// Act
	if err := peer.Server.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Assert: and the editor may stand there again.
	awaitRelayRecord(t, log, "the daemon the editor stood on ended the relay as planned")
	if errs := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: "error"}); len(errs) != 0 {
		t.Fatalf("errors = %+v, want none for a planned ending", errs)
	}
	_ = holder
}

// ---- focus ----

func TestAFocusReportMovesTheFocusOnEveryLiveDaemon(t *testing.T) {
	// Arrange
	peer, _ := liveDaemon(t, "daemon-peer")
	holder, _, _ := holderWith(t, peer, emacsOf(unfocusedEditor(), 77))

	// Act
	resp, err := reportFocus(t, holder, focusedEditor())

	// Assert
	if err != nil || resp.GetSuccess().GetNothingHeld() == nil {
		t.Fatalf("ReportEditorFocus = (%v, %v), want success nothing_held", resp, err)
	}
	if !peer.Banners.Focus().Focused() {
		t.Fatal("the other daemon still reads Emacs as unfocused")
	}
}

func TestAFocusGainClaimsTheNewestBannerOfEveryDaemon(t *testing.T) {
	base := time.UnixMilli(1_000_000)
	banner := func(ws string, at time.Duration) desktopnotify.Claim {
		return desktopnotify.Claim{Held: true, Target: desktopnotify.Target{ID: ids.WorkspaceID(ws), Dir: "/work/" + ws}, MadeAt: base.Add(at)}
	}
	chose := func(c desktopnotify.Claim, at time.Duration) desktopnotify.Claim {
		c.LastChoice = base.Add(at)
		return c
	}
	cases := []struct {
		name       string
		here, peer desktopnotify.Claim
		// want is the claimed workspace, empty for nothing held.
		want string
	}{
		{name: "the other daemon's is newer", here: banner("ws-here", 0), peer: banner("ws-peer", time.Second), want: "ws-peer"},
		{name: "this daemon's is newer", here: banner("ws-here", time.Second), peer: banner("ws-peer", 0), want: "ws-here"},
		{name: "only the other daemon holds one", peer: banner("ws-peer", 0), want: "ws-peer"},
		{name: "the user chose on the other daemon since", here: banner("ws-here", 0), peer: chose(desktopnotify.Claim{}, time.Second)},
		{name: "the user chose here since", here: chose(desktopnotify.Claim{}, time.Second), peer: banner("ws-peer", 0)},
		{name: "the banner is newer than the choice", here: chose(desktopnotify.Claim{}, 0), peer: banner("ws-peer", time.Second), want: "ws-peer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			peer, _ := liveDaemon(t, "daemon-peer")
			holder, _, _ := holderWith(t, peer, emacsOf(unfocusedEditor(), 77))
			holder.Banners.claim, peer.Banners.claim = tc.here, tc.peer

			// Act
			resp, err := reportFocus(t, holder, focusedEditor())

			// Assert
			if err != nil || resp.GetSuccess() == nil {
				t.Fatalf("ReportEditorFocus = (%v, %v), want success", resp, err)
			}
			got := resp.GetSuccess().GetBanner().GetWorkspace()
			if got.GetId() != tc.want || (tc.want == "") != (resp.GetSuccess().GetNothingHeld() != nil) {
				t.Fatalf("claim = %v, want %q", resp.GetSuccess(), tc.want)
			}
			if tc.want != "" && got.GetDir() != "/work/"+tc.want {
				t.Fatalf("claimed directory = %q, want the workspace's", got.GetDir())
			}
		})
	}
}

func TestADaemonThatCannotTakeTheFocusLeavesTheReportStanding(t *testing.T) {
	cases := []struct {
		name string
		peer func(t *testing.T) string
		// level and message are the record the failed telling leaves.
		level, message string
	}{
		{name: "one that no longer runs", peer: goneAddress, level: "info", message: "a daemon to tell what Emacs reported no longer runs"},
		{name: "one that fails", peer: func(t *testing.T) string {
			return brokenDaemon(t, func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) })
		}, level: "error", message: "another daemon was not told what Emacs reported; it goes on with what it had"},
		{name: "one of a build with no relay", peer: olderBuild, level: "info", message: "a daemon of an older build has no call to be told what Emacs reported by"},
		{name: "one the editor does not stand on yet", peer: func(t *testing.T) string {
			peer, _ := liveDaemon(t, "daemon-peer")
			return hostOf(t, peer)
		}, level: "info", message: "another daemon has no editor to take what Emacs reported; the editor is stood there unless it already is being"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the peer joins only after the stream, which is so
			// never relayed to it.
			holder, log := liveDaemon(t, "daemon-holder")
			dialEmacsDaemon(t, holder, testStreamContext(t), emacsDaemonRequest)
			address := tc.peer(t)
			holder.Peers.set(address)
			holder.Banners.claim = desktopnotify.Claim{Held: true, Target: desktopnotify.Target{ID: testWorkspaceID, Dir: testWorkspaceDir}}

			// Act
			resp, err := reportFocus(t, holder, focusedEditor())

			// Assert
			if err != nil || resp.GetSuccess().GetBanner().GetWorkspace().GetId() != string(testWorkspaceID) {
				t.Fatalf("ReportEditorFocus = (%v, %v), want this daemon's own claim", resp, err)
			}
			logged := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: tc.level, Operation: opEditorFocus, Message: tc.message})
			if len(logged) != 1 || logged[0].Context["target"] != address {
				t.Fatalf("records = %+v, want one %s naming the daemon", log.Records(), tc.level)
			}
		})
	}
}

func TestATellingWhoseMessageIsOfTheWrongTypeIsRecorded(t *testing.T) {
	// Arrange
	h, log := liveDaemon(t, "daemon-holder")
	peer, _ := liveDaemon(t, "daemon-peer")

	// Act: an answer that is no protobuf message, a defect of the caller's.
	_, told := tellPeer[zettelv1.RelayEditorFocusRequest, struct{}](context.Background(), h.Server.(*server), opEditorFocus,
		hostOf(t, peer), zettelv1connect.ZettelRelayEditorFocusProcedure, &zettelv1.RelayEditorFocusRequest{Focus: focusedEditor()}, nil)

	// Assert
	if told {
		t.Fatal("tellPeer said the peer was told")
	}
	logged := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: "error", Operation: opEditorFocus})
	if len(logged) != 1 || !strings.Contains(fmt.Sprint(logged[0].Context["cause"]), carry.ErrWrongMessage.Error()) {
		t.Fatalf("records = %+v, want one ERROR naming the wrong message", log.Records())
	}
}

func TestAFocusGainedWhileTheStreamMovedIsStillClaimed(t *testing.T) {
	// Arrange: the elder stood Emacs here unfocused, and Emacs gained the
	// focus before its own stream arrived.
	h, _ := liveDaemon(t, "daemon-here", "daemon-elder")
	relayedStream(t, h, relayRequest("daemon-elder"))
	dialEmacsDaemon(t, h, testStreamContext(t), &zettelv1.WatchDaemonRequest{Client: &zettelv1.WatchDaemonRequest_Emacs{Emacs: emacsOf(focusedEditor(), 77)}})
	h.Banners.claim = desktopnotify.Claim{Held: true, Target: desktopnotify.Target{ID: testWorkspaceID, Dir: testWorkspaceDir}}

	// Act: Emacs reports its focus as it links.
	resp, err := reportFocus(t, h, focusedEditor())

	// Assert
	if err != nil || resp.GetSuccess().GetBanner().GetWorkspace().GetId() != string(testWorkspaceID) {
		t.Fatalf("ReportEditorFocus = (%v, %v), want the banner held for the gain", resp, err)
	}
}

func TestAFocusReportWhoseCallerLeftIsNoFailure(t *testing.T) {
	// Arrange
	h, log := liveDaemon(t, "daemon-holder")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	claim := h.Server.(*server).relayFocus(ctx, goneAddress(t), true)

	// Assert
	if claim.Held {
		t.Fatalf("claim = %+v, want none", claim)
	}
	if logged := log.Records(); len(logged) != 1 || logged[0].Level != "info" {
		t.Fatalf("records = %+v, want one INFO", logged)
	}
}

func TestAFocusThatMovedWhileTheRelayWasOpeningIsRestated(t *testing.T) {
	cases := []struct {
		name string
		// opened is the focus the relay's request stated.
		opened bool
		want   bool
	}{
		{name: "it moved", opened: true, want: false},
		{name: "it did not move", opened: false, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: Emacs is unfocused now, and the peer's editor stands
			// focused, which a restatement alone would change.
			peer, _ := liveDaemon(t, "daemon-peer")
			req := relayRequest("daemon-holder")
			req.Focus = focusedEditor()
			relayedStream(t, peer, req)
			holder, _ := liveDaemon(t, "daemon-holder")
			dialEmacsDaemon(t, holder, testStreamContext(t), emacsDaemonRequest)

			relay := &editorRelay{target: hostOf(t, peer), settled: make(chan struct{})}
			sink := &editorRelaySink{s: holder.Server.(*server), w: &daemonWatcher{ctx: context.Background()}, relay: relay, focused: tc.opened}

			// Act
			err := sink.Send(&zettelv1.RelayEditorResponse{Push: &zettelv1.RelayEditorResponse_Attached{Attached: &zettelv1.RelayEditorAttached{}}})

			// Assert
			if err != nil {
				t.Fatalf("Send = %v, want the relay kept", err)
			}
			<-relay.settled
			if got := peer.Banners.Focus().Focused(); got != tc.want {
				t.Fatalf("the peer's focus = %v, want %v", got, tc.want)
			}
		})
	}
}

func relayFocusReport(t *testing.T, h *harness, focus *zettelv1.EditorFocus) (*zettelv1.RelayEditorFocusResponse, error) {
	t.Helper()
	resp, err := h.Client.RelayEditorFocus(context.Background(), connect.NewRequest(&zettelv1.RelayEditorFocusRequest{Focus: focus}))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

func TestRelayEditorFocusAnswersWhatThisDaemonHeld(t *testing.T) {
	made, chose := time.UnixMilli(2000), time.UnixMilli(1000)
	held := desktopnotify.Claim{Held: true, Target: desktopnotify.Target{ID: testWorkspaceID, Dir: testWorkspaceDir}, MadeAt: made, LastChoice: chose}
	cases := []struct {
		name   string
		claim  desktopnotify.Claim
		focus  *zettelv1.EditorFocus
		want   *zettelv1.RelayEditorFocusSuccess
		claims int
	}{
		{name: "a gain with a banner held", claim: held, focus: focusedEditor(), claims: 1, want: &zettelv1.RelayEditorFocusSuccess{
			Banner:         &zettelv1.RelayEditorFocusBanner{Workspace: &workspacev1.WorkspaceRef{Id: string(testWorkspaceID), Dir: testWorkspaceDir}, MadeAtMs: 2000},
			LastChoiceAtMs: proto.Int64(1000),
		}},
		{name: "a gain with nothing held or chosen", focus: focusedEditor(), claims: 1, want: &zettelv1.RelayEditorFocusSuccess{}},
		{name: "no gain", claim: held, focus: unfocusedEditor(), want: &zettelv1.RelayEditorFocusSuccess{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h, _ := liveDaemon(t, "daemon-peer")
			relayedStream(t, h, relayRequest("daemon-holder"))
			h.Banners.claim = tc.claim

			// Act
			resp, err := relayFocusReport(t, h, tc.focus)

			// Assert
			if err != nil || !proto.Equal(resp.GetSuccess(), tc.want) {
				t.Fatalf("RelayEditorFocus = (%v, %v), want %v", resp, err, tc.want)
			}
			if n := h.Banners.claimCount(); n != tc.claims {
				t.Fatalf("claims = %d, want %d", n, tc.claims)
			}
		})
	}
}

func TestRelayEditorFocusWithNoEditorStanding(t *testing.T) {
	// Arrange
	h, _ := liveDaemon(t, "daemon-peer")

	// Act
	resp, err := relayFocusReport(t, h, focusedEditor())

	// Assert
	if err != nil || resp.GetError().GetNoEditor() == nil {
		t.Fatalf("RelayEditorFocus = (%v, %v), want no_editor", resp, err)
	}
}

func TestRelayEditorFocusRefusesAReportWithNoFocus(t *testing.T) {
	// Arrange
	h, _ := liveDaemon(t, "daemon-peer")

	// Act
	_, err := relayFocusReport(t, h, nil)

	// Assert
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("RelayEditorFocus = %v, want invalid_argument", err)
	}
}

// ---- the request ----

func TestARelayRequestMissingARequiredFieldIsRefused(t *testing.T) {
	cases := []struct {
		name  string
		field string
		spoil func(*zettelv1.RelayEditorRequest)
	}{
		{name: "no Emacs", field: "editor", spoil: func(r *zettelv1.RelayEditorRequest) { r.Editor = nil }},
		{name: "no focus", field: "focus", spoil: func(r *zettelv1.RelayEditorRequest) { r.Focus = nil }},
		{name: "a process with no pid", field: "process.pid", spoil: func(r *zettelv1.RelayEditorRequest) { r.Process = &zettelv1.EditorProcess{} }},
		{name: "no stream of the holder's", field: "holder.stream", spoil: func(r *zettelv1.RelayEditorRequest) { r.Holder.Stream = 0 }},
		{name: "no holder", field: "holder.instance", spoil: func(r *zettelv1.RelayEditorRequest) { r.Holder = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h, _ := liveDaemon(t, "daemon-peer")
			req := relayRequest("daemon-holder")
			tc.spoil(req)

			// Act
			stream, err := h.Client.RelayEditor(testStreamContext(t), connect.NewRequest(req))
			if err == nil && !stream.Receive() {
				err = stream.Err()
			}

			// Assert
			if connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("RelayEditor = %v, want invalid_argument naming %s", err, tc.field)
			}
		})
	}
}
