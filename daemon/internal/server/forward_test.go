package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	conversationv1 "zettel/proto/conversation/v1"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/workspaceapi"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/h2cclient"
	"zettel/daemon/internal/ids"
)

// hostOf answers the host:port of a harness's server.
func hostOf(t *testing.T, h *harness) string {
	t.Helper()
	u, err := url.Parse(h.HTTP.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

func TestACallIsServedByTheDaemonThatServesItsWorkspace(t *testing.T) {
	cases := []struct {
		name      string
		standing  workspaceapi.Standing
		successor bool
		incumbent bool
		forwarded bool
		want      string
	}{
		{name: "a workspace this daemon serves is served here", standing: workspaceapi.StandingOwned, successor: true, want: "here"},
		{name: "a transferred workspace is served by the successor", standing: workspaceapi.StandingTransferringAway, successor: true, want: "there"},
		{name: "a workspace not yet adopted is served by the daemon its serving row names", standing: workspaceapi.StandingNotYetAdopted, incumbent: true, want: "there"},
		{name: "a workspace whose row stands released for its adoption here is served here", standing: workspaceapi.StandingNotYetAdopted, want: "here"},
		{name: "a call already forwarded is never forwarded again", standing: workspaceapi.StandingTransferringAway, successor: true, forwarded: true, want: "here"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the serving daemon, and this one.
			there := newHarness(t)
			there.Verbs.api.status = &zettelv1.WorkspaceStatus{Workspace: ref(), Name: "there"}
			target := hostOf(t, there)
			here := newHarness(t, func(d *Deps) {
				d.Ownership = &fakeOwnership{standing: tc.standing}
				d.SuccessorAddress = func() string {
					if tc.successor {
						return target
					}
					return ""
				}
				d.ServingElsewhere = func(context.Context, ids.WorkspaceID) (string, bool, error) {
					if tc.incumbent {
						return target, true, nil
					}
					return "", false, nil
				}
			})
			here.Verbs.api.status = &zettelv1.WorkspaceStatus{Workspace: ref(), Name: "here"}
			req := connect.NewRequest(&zettelv1.GetWorkspaceStatusRequest{Workspace: ref()})
			if tc.forwarded {
				req.Header().Set(ForwardedHeader, "1")
			}

			// Act
			resp, err := here.Unmarked.GetWorkspaceStatus(context.Background(), req)

			// Assert
			if err != nil {
				t.Fatalf("GetWorkspaceStatus: %v", err)
			}
			if got := resp.Msg.GetSuccess().GetStatus().GetName(); got != tc.want {
				t.Fatalf("served by %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAForwardedStreamRelaysEveryMessageFromTheServingDaemon(t *testing.T) {
	// Arrange: the serving daemon's stream sends two messages and ends; this
	// daemon's forwards it.
	sawForwarded := make(chan bool, 1)
	_, client := streamPair(t, forwardingServer(), func(_ context.Context, req *watchRequest, stream *watchStream) error {
		sawForwarded <- req.Header().Get(ForwardedHeader) != ""
		for range 2 {
			if err := stream.Send(&zettelv1.WatchHostWorkspaceResponse{}); err != nil {
				return err
			}
		}
		return nil
	})

	// Act
	stream, err := client.CallServerStream(context.Background(), connect.NewRequest(&zettelv1.WatchHostWorkspaceRequest{Workspace: ref()}))
	if err != nil {
		t.Fatalf("CallServerStream: %v", err)
	}
	defer stream.Close()
	received := 0
	for stream.Receive() {
		received++
	}

	// Assert
	if stream.Err() != nil || received != 2 {
		t.Fatalf("relayed %d messages (%v), want both", received, stream.Err())
	}
	if !<-sawForwarded {
		t.Fatal("the serving daemon saw no forwarded mark on the call")
	}
}

func TestACallWhoseStandingCannotBeReadIsAFailureNotAForward(t *testing.T) {
	// Arrange
	here := newHarness(t, func(d *Deps) {
		d.Ownership = &fakeOwnership{err: errors.New("the rollout is gone")}
	})

	// Act
	_, err := here.Unmarked.GetWorkspaceStatus(context.Background(), connect.NewRequest(&zettelv1.GetWorkspaceStatusRequest{Workspace: ref()}))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "the rollout is gone") {
		t.Fatalf("GetWorkspaceStatus = %v, want the standing's failure", err)
	}
}

// TestAWorkspaceHandedOnIsServedByTheDaemonItsRowNames pins a workspace that
// went past this daemon's successor, to a third daemon the row names.
func TestAWorkspaceHandedOnIsServedByTheDaemonItsRowNames(t *testing.T) {
	cases := []struct {
		name      string
		row       string
		successor string
		closed    bool
		want      string
		wantRead  bool
	}{
		{name: "a row naming a third daemon", row: "third", successor: "successor", want: "third", wantRead: true},
		{name: "a released row, for a workspace its successor is adopting", successor: "successor", want: "successor", wantRead: true},
		{name: "a released row, with no successor", wantRead: true},
		{name: "a closed surface, which reads no row", row: "third", successor: "successor", closed: true, want: "successor"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			read := false
			h := newHarness(t, func(d *Deps) {
				d.Ownership = &fakeOwnership{standing: workspaceapi.StandingTransferringAway}
				d.SuccessorAddress = func() string { return tc.successor }
				d.ServingElsewhere = func(context.Context, ids.WorkspaceID) (string, bool, error) {
					read = true
					return tc.row, tc.row != "", nil
				}
			})
			h.Server.(*server).registryClosed = tc.closed

			// Act
			target, ok, err := h.Server.(*server).servingTarget(context.Background(), "GetWorkspaceStatus", testWorkspaceID)

			// Assert
			if err != nil || target != tc.want || ok != (tc.want != "") {
				t.Fatalf("servingTarget = (%q, %v, %v), want %q", target, ok, err, tc.want)
			}
			if read != tc.wantRead {
				t.Fatalf("the serving row was read: %v, want %v", read, tc.wantRead)
			}
		})
	}
}

// TestAWorkspaceNotYetAdoptedIsServedHereOnceTheSurfaceHasClosed pins that its
// serving row is not read then: the state client may be closed beneath it.
func TestAWorkspaceNotYetAdoptedIsServedHereOnceTheSurfaceHasClosed(t *testing.T) {
	// Arrange
	read := false
	h := newHarness(t, func(d *Deps) {
		d.Ownership = &fakeOwnership{standing: workspaceapi.StandingNotYetAdopted}
		d.ServingElsewhere = func(context.Context, ids.WorkspaceID) (string, bool, error) {
			read = true
			return "elder", true, nil
		}
	})
	h.Server.(*server).registryClosed = true

	// Act
	target, ok, err := h.Server.(*server).servingTarget(context.Background(), "GetWorkspaceStatus", testWorkspaceID)

	// Assert
	if err != nil || ok || target != "" || read {
		t.Fatalf("servingTarget = (%q, %v, %v), row read %v; want the call served here and no read", target, ok, err, read)
	}
}

// TestAServingReadTheCallersEndCutIsNoError pins the level of a serving read
// that fails, for each standing that makes one: a caller that left is no error
// of the daemon's. No daemon is named, the successor included.
func TestAServingReadTheCallersEndCutIsNoError(t *testing.T) {
	broken := errors.New("the registry is gone")
	cases := []struct {
		name     string
		serving  workspaceapi.Standing
		standing error
		row      error
		level    string
		message  string
	}{
		{name: "the standing, cut by the caller", standing: context.Canceled, level: "info", message: "the call's serving standing was not resolved; the call's context ended"},
		{name: "the standing, broken", standing: broken, level: "error", message: "could not resolve the call's serving standing to forward it"},
		{name: "the row of a workspace not yet adopted, cut by the caller", serving: workspaceapi.StandingNotYetAdopted, row: context.Canceled, level: "info", message: "the workspace's serving row was not read to forward the call; the call's context ended"},
		{name: "the row of a workspace not yet adopted, broken", serving: workspaceapi.StandingNotYetAdopted, row: broken, level: "error", message: "could not read the workspace's serving row to forward the call"},
		{name: "the row of a workspace handed on, cut by the caller", serving: workspaceapi.StandingTransferringAway, row: context.Canceled, level: "info", message: "the workspace's serving row was not read to forward the call; the call's context ended"},
		{name: "the row of a workspace handed on, broken", serving: workspaceapi.StandingTransferringAway, row: broken, level: "error", message: "could not read the workspace's serving row to forward the call"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			h := newHarness(t, func(d *Deps) {
				d.Log = &fakeSurfaces{global: log}
				d.Ownership = &fakeOwnership{standing: tc.serving, err: tc.standing}
				d.ServingElsewhere = func(context.Context, ids.WorkspaceID) (string, bool, error) { return "", false, tc.row }
			})

			// Act
			target, ok, err := h.Server.(*server).servingTarget(context.Background(), "GetWorkspaceStatus", testWorkspaceID)

			// Assert
			if want := errors.Join(tc.standing, tc.row); err == nil || !errors.Is(want, err) || target != "" || ok {
				t.Fatalf("servingTarget = (%q, %v, %v), want %v and no daemon", target, ok, err, want)
			}
			records := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Operation: "daemon.server.forward"})
			if len(records) != 1 || records[0].Level != tc.level || records[0].Message != tc.message {
				t.Fatalf("records = %+v, want %q alone, at %s", records, tc.message, tc.level)
			}
		})
	}
}

func TestNewRefusesNoForwardingClientOrSharedAddressSource(t *testing.T) {
	cases := []struct {
		name    string
		without func(*Deps)
		want    string
	}{
		{name: "no forwarding client", without: func(d *Deps) { d.Forward = nil }, want: "the forwarding client"},
		{name: "no shared address source", without: func(d *Deps) { d.SharedAddress = nil }, want: "a shared address source"},
		{name: "no daemon instance address lookup", without: func(d *Deps) { d.InstanceAddress = nil }, want: "the daemon instance address lookup"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			deps := h.withoutDep(tc.without)

			// Act
			_, err := New(deps)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("New = %v, want the refusal naming %s", err, tc.want)
			}
		})
	}
}

func TestAHandoverRefusalNamesOnlyADaemonOtherThanTheOneAnswering(t *testing.T) {
	const shared, incumbent = "127.0.0.1:41000", "127.0.0.1:8888"
	cases := []struct {
		name   string
		arm    string
		shared string
		fields map[string]any
		want   any
	}{
		{name: "transferring_away names the shared address the successor takes over", arm: workspaceapi.ArmTransferringAway, shared: shared, want: shared},
		{name: "not_yet_adopted names none while the daemons share an address", arm: workspaceapi.ArmNotYetAdopted, shared: shared},
		{name: "not_yet_adopted drops the shared address its component set", arm: workspaceapi.ArmNotYetAdopted, shared: shared, fields: map[string]any{"address": shared}},
		{name: "not_yet_adopted names the incumbent at an address of its own", arm: workspaceapi.ArmNotYetAdopted, want: incumbent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.SharedAddress = tc.shared
			h.IncumbentAddress = incumbent

			// Act
			got := h.Server.(*server).fill(refusal{Arm: tc.arm, Fields: tc.fields})

			// Assert
			if got.Fields["address"] != tc.want {
				t.Fatalf("the refusal named %v, want %v", got.Fields["address"], tc.want)
			}
		})
	}
}

func TestARelayedStreamEndsWithTheForwardingDaemonsLife(t *testing.T) {
	// Arrange: the serving daemon's stream sends one message and stands.
	life, endLife := context.WithCancel(context.Background())
	defer endLife()
	here := forwardingServer()
	here.life = life
	targetEnded := make(chan struct{})
	_, client := streamPair(t, here, func(ctx context.Context, _ *watchRequest, stream *watchStream) error {
		if err := stream.Send(&zettelv1.WatchHostWorkspaceResponse{}); err != nil {
			return err
		}
		<-ctx.Done()
		close(targetEnded)
		return nil
	})
	stream, err := client.CallServerStream(context.Background(), connect.NewRequest(&zettelv1.WatchHostWorkspaceRequest{Workspace: ref()}))
	if err != nil {
		t.Fatalf("CallServerStream: %v", err)
	}
	defer stream.Close()
	if !stream.Receive() {
		t.Fatalf("the first relayed message never came: %v", stream.Err())
	}

	// Act: the forwarding daemon begins its exit.
	endLife()

	// Assert: the relayed stream ends, so the client re-opens it elsewhere.
	if !stream.Receive() || stream.Msg().GetEnding() == nil {
		t.Fatalf("the relayed stream ended on %v (%v), want the planned ending", stream.Msg(), stream.Err())
	}
	if stream.Receive() || stream.Err() != nil {
		t.Fatalf("the relayed stream went on after its ending (%v), want it ended cleanly", stream.Err())
	}
	// The serving daemon's stream ends too.
	<-targetEnded
}

func TestPlannedEndingIsTheResponsesOwnArm(t *testing.T) {
	// Act
	host, hostHas := plannedEnding[zettelv1.WatchHostWorkspaceResponse]()
	feed, feedHas := plannedEnding[zettelv1.WatchFeedResponse]()

	// Assert
	if !hostHas || host.GetEnding() == nil {
		t.Fatalf("host ending = %v (%v), want its ending arm set", host, hostHas)
	}
	if feedHas || feed != nil {
		t.Fatalf("feed ending = %v (%v), want none: its response has no such arm", feed, feedHas)
	}
}

func TestAnAdoptCallGoesToTheSuccessorWhileAHandoverHasOne(t *testing.T) {
	cases := []struct {
		name      string
		rpc       string
		successor string
		want      string
		wantOK    bool
	}{
		{name: "a web adopt goes to the successor", rpc: "AdoptWebWorkspace", successor: "127.0.0.1:2", want: "127.0.0.1:2", wantOK: true},
		{name: "a host adopt goes to the successor", rpc: "AdoptHostWorkspace", successor: "127.0.0.1:2", want: "127.0.0.1:2", wantOK: true},
		{name: "an adopt with no handover in flight is decided by its standing", rpc: "AdoptWebWorkspace"},
		{name: "any other call is decided by its standing", rpc: "GetWorkspaceStatus", successor: "127.0.0.1:2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, ok := adoptTarget(tc.rpc, tc.successor)

			// Assert
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("adoptTarget(%q, %q) = (%q, %v), want (%q, %v)", tc.rpc, tc.successor, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestRequestInstanceNamesTheDaemonACallNames(t *testing.T) {
	attachment := &zettelv1.PageAttachment{Instance: "daemon-there", Sequence: 3}
	cases := []struct {
		name      string
		msg       proto.Message
		want      string
		wantNamed bool
	}{
		{name: "a subscribe names the daemon that issued its attachment", msg: &zettelv1.SubscribePageRequest{Attachment: attachment}, want: "daemon-there", wantNamed: true},
		{name: "an unsubscribe names the daemon that issued its attachment", msg: &zettelv1.UnsubscribePageRequest{Attachment: attachment}, want: "daemon-there", wantNamed: true},
		{name: "a feed tail names the daemon that minted its token", msg: &zettelv1.WatchFeedRequest{Watch: &zettelv1.FeedWatchToken{Value: "ft-1", Instance: "daemon-there"}}, want: "daemon-there", wantNamed: true},
		{name: "a page call with no attachment still names no workspace to route by", msg: &zettelv1.SubscribePageRequest{
			Request: &zettelv1.SubscribePageRequest_Footer{Footer: &zettelv1.WatchFooterRequest{Workspace: ref()}},
		}, wantNamed: true},
		{name: "any other call names no daemon", msg: &zettelv1.GetWorkspaceStatusRequest{Workspace: ref()}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, named := requestInstance(tc.msg)

			// Assert
			if got != tc.want || named != tc.wantNamed {
				t.Fatalf("requestInstance = (%q, %v), want (%q, %v)", got, named, tc.want, tc.wantNamed)
			}
		})
	}
}

func TestAPageCallIsServedByTheDaemonItsAttachmentNames(t *testing.T) {
	lookupFailed := errors.New("the life lock could not be probed")
	cases := []struct {
		name      string
		instance  string
		forwarded bool
		lookupErr error
		want      string
		wantErr   bool
	}{
		{name: "this daemon's own attachment is served here, whichever daemon serves the arm's workspace", instance: string(testInstance)},
		{name: "another running daemon's attachment goes to that daemon", instance: "daemon-there", want: "127.0.0.1:2"},
		{name: "an attachment of a daemon that no longer runs is answered here", instance: "daemon-that-exited"},
		{name: "a call already forwarded is never forwarded again", instance: "daemon-there", forwarded: true},
		{name: "a daemon that cannot be looked up is a failure, not a forward", instance: "daemon-there", lookupErr: lookupFailed, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a workspace handed to a successor, which the page call
			// must NOT be routed by.
			log := &recordingLogger{}
			h := newHarness(t, func(d *Deps) {
				d.Log = &fakeSurfaces{global: log}
				d.Ownership = &fakeOwnership{standing: workspaceapi.StandingTransferringAway}
				d.SuccessorAddress = func() string { return "127.0.0.1:9" }
				if tc.lookupErr != nil {
					d.InstanceAddress = func(ids.InstanceID) (string, bool, error) { return "", false, tc.lookupErr }
				}
			})
			h.Instances = map[ids.InstanceID]string{"daemon-there": "127.0.0.1:2"}
			header := http.Header{}
			if tc.forwarded {
				header.Set(ForwardedHeader, "1")
			}
			msg := footerSubscription("page-1", &zettelv1.PageAttachment{Instance: tc.instance, Sequence: 1})

			// Act
			target, ok, err := h.Server.(*server).forwardTarget(context.Background(), "SubscribePage", header, msg)

			// Assert
			if (err != nil) != tc.wantErr || target != tc.want || ok != (tc.want != "") {
				t.Fatalf("forwardTarget = (%q, %v, %v), want %q (error %v)", target, ok, err, tc.want, tc.wantErr)
			}
			if tc.wantErr {
				var recorded bool
				for _, rec := range log.at("ERROR") {
					if rec.Operation == "daemon.server.forward" && rec.Context["instance"] == tc.instance && rec.Context["rpc"] == "SubscribePage" {
						recorded = true
					}
				}
				if !recorded {
					t.Fatalf("the failed lookup was not recorded; got %v", log.records())
				}
			}
		})
	}
}

// TestAMergeNamedByItsNameIsRoutedByItsWorkspace: a requeue or discard by name
// reaches the daemon the same call by ref does.
func TestAMergeNamedByItsNameIsRoutedByItsWorkspace(t *testing.T) {
	requests := map[string]proto.Message{
		"RequeueMerge": &zettelv1.RequeueMergeRequest{Merge: &zettelv1.RequeueMergeRequest_Name{Name: "fix"}},
		"DiscardMerge": &zettelv1.DiscardMergeRequest{Merge: &zettelv1.DiscardMergeRequest_Name{Name: "fix"}},
	}
	cases := []struct {
		name     string
		standing workspaceapi.Standing
		// row is the daemon the workspace's serving row names, none while it
		// stands released.
		row      string
		namedErr error
		want     string
		wantErr  bool
	}{
		{name: "a workspace this daemon serves is served here", standing: workspaceapi.StandingOwned, row: "127.0.0.1:8"},
		{name: "a workspace an older daemon still serves goes there", standing: workspaceapi.StandingNotYetAdopted, row: "127.0.0.1:8", want: "127.0.0.1:8"},
		{name: "a workspace handed on goes to the successor", standing: workspaceapi.StandingTransferringAway, want: "127.0.0.1:9"},
		{name: "a workspace handed on past the successor goes to the daemon its row names", standing: workspaceapi.StandingTransferringAway, row: "127.0.0.1:7", want: "127.0.0.1:7"},
		{name: "a name that names none is answered here", standing: workspaceapi.StandingNotYetAdopted, row: "127.0.0.1:8", namedErr: &mergeapi.RefusalError{Arm: mergeapi.ArmUnknownMerge, Reason: "none"}},
		{name: "a name that cannot be resolved is a failure", standing: workspaceapi.StandingNotYetAdopted, row: "127.0.0.1:8", namedErr: errors.New("the store is gone"), wantErr: true},
	}
	for rpc, msg := range requests {
		for _, tc := range cases {
			t.Run(rpc+" "+tc.name, func(t *testing.T) {
				// Arrange
				log := &recordingLogger{}
				h := newHarness(t, func(d *Deps) {
					d.Log = &fakeSurfaces{global: log}
					d.Ownership = &fakeOwnership{standing: tc.standing}
					d.SuccessorAddress = func() string { return "127.0.0.1:9" }
					d.ServingElsewhere = func(context.Context, ids.WorkspaceID) (string, bool, error) { return tc.row, tc.row != "", nil }
				})
				h.Merge.named, h.Merge.namedErr = map[string]ids.WorkspaceID{"fix": testWorkspaceID}, tc.namedErr

				// Act
				target, ok, err := h.Server.(*server).forwardTarget(context.Background(), rpc, http.Header{}, msg)

				// Assert
				if (err != nil) != tc.wantErr || target != tc.want || ok != (tc.want != "") {
					t.Fatalf("forwardTarget = (%q, %v, %v), want %q (error %v)", target, ok, err, tc.want, tc.wantErr)
				}
				if errors := log.at("ERROR"); (len(errors) == 1) != tc.wantErr || (tc.wantErr && errors[0].Context["name"] != "fix") {
					t.Fatalf("errors recorded = %+v, want one naming fix: %v", errors, tc.wantErr)
				}
			})
		}
	}
}

func TestAPagesStreamIsServedByTheDaemonThatAcceptedIt(t *testing.T) {
	cases := []struct {
		name     string
		standing workspaceapi.Standing
		request  *zettelv1.WatchPageRequest
	}{
		{name: "a page of a workspace an older daemon still serves", standing: workspaceapi.StandingNotYetAdopted, request: workspacePageRequest("page-1", &zettelv1.WorkspacePageDocument{Workspace: ref()})},
		{name: "a page of a workspace handed to the successor", standing: workspaceapi.StandingTransferringAway, request: workspacePageRequest("page-1", &zettelv1.WorkspacePageDocument{Workspace: ref()})},
		{name: "a page of a workspace this daemon serves", standing: workspaceapi.StandingOwned, request: workspacePageRequest("page-1", &zettelv1.WorkspacePageDocument{Workspace: ref()})},
		{name: "a page that names no workspace", standing: workspaceapi.StandingNotYetAdopted, request: &zettelv1.WatchPageRequest{Page: "page-1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: every other daemon a routing rule could name.
			h := newHarness(t, func(d *Deps) {
				d.Ownership = &fakeOwnership{standing: tc.standing}
				d.SuccessorAddress = func() string { return "127.0.0.1:9" }
				d.ServingElsewhere = func(context.Context, ids.WorkspaceID) (string, bool, error) {
					return "127.0.0.1:8", true, nil
				}
			})

			// Act
			target, ok, err := h.Server.(*server).forwardTarget(context.Background(), "WatchPage", http.Header{}, tc.request)

			// Assert
			if target != "" || ok || err != nil {
				t.Fatalf("forwardTarget = (%q, %v, %v), want the page's stream served here", target, ok, err)
			}
		})
	}
}

// TestAPageOfAWorkspaceStillServedByTheOutgoingDaemonStaysOnTheSuccessor pins
// the handover of 2026-12-23: the successor accepts on the shared address, the
// outgoing daemon still serves a busy workspace and has ended its page
// streams, and that workspace's page reopens at the successor. Sent back to
// the outgoing daemon it was ended at once and reopened without end; held
// here, it stands and draws the workspace through a relay.
func TestAPageOfAWorkspaceStillServedByTheOutgoingDaemonStaysOnTheSuccessor(t *testing.T) {
	// Arrange
	outgoing := newHarness(t, func(d *Deps) { d.Instance = "daemon-outgoing" })
	outgoing.Server.(*server).EndPageStreams()
	successor := servingElsewhereAt(t, hostOf(t, outgoing))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Act
	stream, err := successor.Unmarked.WatchPage(ctx, connect.NewRequest(workspacePageRequest("page-1", &zettelv1.WorkspacePageDocument{Workspace: ref()})))
	if err != nil {
		t.Fatalf("WatchPage: %v", err)
	}
	attached := nextPageFrame(t, cancel, stream).GetAttached()

	// Assert: the successor holds the page, and the outgoing daemon does not.
	if got := attached.GetAttachment().GetInstance(); got != string(testInstance) {
		t.Fatalf("the page was attached by %q, want the successor %q", got, testInstance)
	}
	if _, held := outgoing.Server.(*server).pageFor("page-1"); held {
		t.Fatal("the outgoing daemon holds the page's stream, want it held by the successor alone")
	}

	// Assert: the stream stands, its next frame the workspace's own view
	// relayed from the outgoing daemon rather than a planned ending.
	subscribePage(t, ctx, successor, footerSubscription("page-1", attached.GetAttachment()))
	outgoing.Footer.topic.Publish(footerView(42))
	next := nextPageFrame(t, cancel, stream)
	if footerMark(next.GetPush().GetFooter().GetFooter()) != 42 {
		t.Fatalf("the page was sent %v, want the outgoing daemon's footer", next)
	}
}

// TestAnAnnouncedMoveIsAnsweredByTheDaemonItIsMadeTo: the announcer still
// serves the workspace, so a route by its serving row sends the announcement
// back to the daemon that made it.
func TestAnAnnouncedMoveIsAnsweredByTheDaemonItIsMadeTo(t *testing.T) {
	for _, standing := range []workspaceapi.Standing{workspaceapi.StandingOwned, workspaceapi.StandingNotYetAdopted, workspaceapi.StandingTransferringAway} {
		t.Run(fmt.Sprint(standing), func(t *testing.T) {
			// Arrange
			h := newHarness(t, func(d *Deps) {
				d.Ownership = &fakeOwnership{standing: standing}
				d.SuccessorAddress = func() string { return "successor" }
				d.ServingElsewhere = func(context.Context, ids.WorkspaceID) (string, bool, error) { return "announcer", true, nil }
			})
			msg := &zettelv1.AcceptHandedWorkspaceRequest{Workspace: ref(), OutgoingDaemon: "announcer"}

			// Act
			target, ok, err := h.Server.(*server).forwardTarget(context.Background(), "AcceptHandedWorkspace", http.Header{}, msg)

			// Assert
			if err != nil || ok || target != "" {
				t.Fatalf("forwardTarget = (%q, %v, %v), want the announcement answered here", target, ok, err)
			}
		})
	}
}

func TestAnAdoptCallGoesWhereItsWorkspacesRendezvousIs(t *testing.T) {
	cases := []struct {
		name      string
		rpc       string
		standing  workspaceapi.Standing
		elsewhere string
		// armed is whether this daemon armed the workspace's rendezvous as
		// the joining daemon.
		armed bool
		want  string
	}{
		{name: "a workspace this daemon serves adopts on its successor", standing: workspaceapi.StandingOwned, want: "successor"},
		{name: "a workspace this daemon handed on adopts on its successor while its row stands released", standing: workspaceapi.StandingTransferringAway, want: "successor"},
		{name: "a workspace that went past this daemon's successor adopts on the daemon its row names", standing: workspaceapi.StandingTransferringAway, elsewhere: "third", want: "third"},
		{name: "a workspace an older daemon still serves adopts there, never on this daemon's successor", standing: workspaceapi.StandingNotYetAdopted, elsewhere: "elder", want: "elder"},
		{name: "a workspace this daemon is adopting adopts here", standing: workspaceapi.StandingNotYetAdopted},
		{name: "a workspace whose rendezvous this daemon armed adopts here, though an older daemon still holds its serving row", standing: workspaceapi.StandingNotYetAdopted, elsewhere: "elder", armed: true},
		{name: "a call other than an adoption for a workspace whose rendezvous this daemon armed still goes to the older daemon holding its serving row", rpc: "SubmitPrompt", standing: workspaceapi.StandingNotYetAdopted, elsewhere: "elder", armed: true, want: "elder"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a handover to a successor is in flight.
			rpc := tc.rpc
			if rpc == "" {
				rpc = "AdoptWebWorkspace"
			}
			h := newHarness(t, func(d *Deps) {
				d.Rollout = &fakeRollout{rendezvousArmed: tc.armed}
				d.Ownership = &fakeOwnership{standing: tc.standing}
				d.SuccessorAddress = func() string { return "successor" }
				d.ServingElsewhere = func(context.Context, ids.WorkspaceID) (string, bool, error) {
					return tc.elsewhere, tc.elsewhere != "", nil
				}
			})

			// Act
			target, ok, err := h.Server.(*server).servingTarget(context.Background(), rpc, "ws-1")

			// Assert
			if err != nil || target != tc.want || ok != (tc.want != "") {
				t.Fatalf("servingTarget = (%q, %v, %v), want %q", target, ok, err, tc.want)
			}
		})
	}
}

func TestAForwardedStreamIsAcceptedWhenItsTargetAcceptsWithNothingPushed(t *testing.T) {
	// Arrange: the serving daemon accepts a web link and pushes nothing.
	there := newHarness(t, func(d *Deps) { d.Instance = "daemon-there" })
	here := servingElsewhereAt(t, hostOf(t, there))
	ctx, cancel := context.WithTimeout(context.Background(), relayBound)
	defer cancel()

	// Act
	stream, err := here.Unmarked.WatchWebWorkspace(ctx,
		connect.NewRequest(&zettelv1.WatchWebWorkspaceRequest{Workspace: ref(), WebappBuild: "webapp-test"}))
	if err != nil {
		t.Fatalf("open the stream: %v", err)
	}
	header := stream.ResponseHeader()

	// Assert
	if header.Get(AcceptedHeader) == "" {
		t.Fatalf("the forwarded stream stated no acceptance within %s", relayBound)
	}
}

// sinkOf collects what a piped stream wrote.
type sinkOf[R any] struct{ got []*R }

func (s *sinkOf[R]) Send(msg *R) error {
	s.got = append(s.got, msg)
	return nil
}

func TestPipeStreamStatesItsTargetsAcceptanceOnce(t *testing.T) {
	refusal := connect.NewError(connect.CodeFailedPrecondition, errors.New("refused"))
	cases := []struct {
		name string
		// states is whether the target states acceptance in its headers.
		states bool
		// messages is how many messages the target sends.
		messages int
		// end is what the target's stream returns.
		end          error
		wantAccepted int
		wantErr      bool
	}{
		{name: "a target that states acceptance and pushes nothing is accepted", states: true, wantAccepted: 1},
		{name: "a target that states acceptance and pushes is accepted once", states: true, messages: 2, wantAccepted: 1},
		{name: "a target that pushes without stating acceptance is accepted by its first message", messages: 2, wantAccepted: 1},
		{name: "a target that refuses is never accepted, and its refusal is the answer", end: refusal, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			target := scriptedFooterDaemon(t, func(_ context.Context, _ *connect.Request[zettelv1.WatchFooterRequest], stream *connect.ServerStream[zettelv1.WatchFooterResponse]) error {
				if tc.states {
					stream.ResponseHeader().Set(AcceptedHeader, "1")
				}
				for range tc.messages {
					if err := stream.Send(&zettelv1.WatchFooterResponse{}); err != nil {
						return err
					}
				}
				return tc.end
			})
			s := &server{log: dlog.NewTestLogger(), life: context.Background(), deps: Deps{Forward: h2cclient.Client()}}
			sink := &sinkOf[zettelv1.WatchFooterResponse]{}
			accepted := 0

			// Act
			err := pipeStream[zettelv1.WatchFooterRequest, zettelv1.WatchFooterResponse](context.Background(), s, "WatchFooter", target,
				zettelv1connect.ZettelWatchFooterProcedure, connect.NewRequest(&zettelv1.WatchFooterRequest{Workspace: ref()}), sink,
				func() { accepted++ })

			// Assert
			if (err != nil) != tc.wantErr || accepted != tc.wantAccepted || len(sink.got) != tc.messages {
				t.Fatalf("pipeStream = %v with %d acceptances and %d messages, want error %v, %d and %d",
					err, accepted, len(sink.got), tc.wantErr, tc.wantAccepted, tc.messages)
			}
		})
	}
}

// refusingAddress answers a loopback address nothing listens on: a listener
// opened and closed, as an exiting daemon's private listener is.
func refusingAddress(t *testing.T) string {
	t.Helper()
	closed := httptest.NewServer(http.NotFoundHandler())
	u, err := url.Parse(closed.URL)
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	return u.Host
}

// THE 2026-11-19 FAILURE, PINNED: an exiting daemon closes its listener
// before its life lock is freed, so a call forwarded to it in that span is
// refused. It is answered here, as a call for a daemon that no longer runs
// is, and never fails at the client.
func TestACallForwardedToADaemonThatNoLongerAcceptsIsAnsweredHere(t *testing.T) {
	t.Run("a page call for an exiting daemon's attachment is answered page_gone", func(t *testing.T) {
		// Arrange: the attachment's daemon still holds its life lock, and
		// its listener is closed.
		log := &recordingLogger{}
		h := newHarness(t, func(d *Deps) { d.Log = &fakeSurfaces{global: log} })
		gone := refusingAddress(t)
		h.Instances = map[ids.InstanceID]string{"daemon-exiting": gone}
		msg := footerSubscription("page-1", &zettelv1.PageAttachment{Instance: "daemon-exiting", Sequence: 1})

		// Act
		resp, err := h.Unmarked.SubscribePage(context.Background(), connect.NewRequest(msg))

		// Assert
		if err != nil || resp.Msg.GetSuccess().GetPageGone() == nil {
			t.Fatalf("SubscribePage = (%v, %v), want page_gone answered here", resp, err)
		}
		var recorded bool
		for _, rec := range log.at("INFO") {
			if rec.Operation == "daemon.server.forward" && rec.Context["rpc"] == "SubscribePage" && rec.Context["target"] == gone &&
				rec.Message == "the daemon a call was forwarded to no longer accepts connections; the call is answered here" {
				recorded = true
			}
		}
		if !recorded {
			t.Fatalf("the refused forward was not recorded; got %v", log.records())
		}
	})
	t.Run("a call for a workspace whose serving daemon is exiting is answered here", func(t *testing.T) {
		// Arrange
		gone := refusingAddress(t)
		here := newHarness(t, func(d *Deps) {
			d.Ownership = &fakeOwnership{standing: workspaceapi.StandingTransferringAway}
			d.SuccessorAddress = func() string { return gone }
		})
		here.Verbs.api.status = &zettelv1.WorkspaceStatus{Workspace: ref(), Name: "here"}

		// Act
		resp, err := here.Unmarked.GetWorkspaceStatus(context.Background(), connect.NewRequest(&zettelv1.GetWorkspaceStatusRequest{Workspace: ref()}))

		// Assert
		if err != nil || resp.Msg.GetSuccess().GetStatus().GetName() != "here" {
			t.Fatalf("GetWorkspaceStatus = (%v, %v), want it served here", resp, err)
		}
	})
}

func TestPipeStreamAnswersATargetThatNoLongerAcceptsAsGone(t *testing.T) {
	// Arrange
	const procedure = "/zettel.v1.Zettel/WatchHostWorkspace"
	log := dlog.NewTestLogger()
	s := &server{log: log, life: context.Background(), deps: Deps{Forward: h2cclient.Client()}}
	gone := refusingAddress(t)
	accepted := false

	// Act
	err := pipeStream[zettelv1.WatchHostWorkspaceRequest, zettelv1.WatchHostWorkspaceResponse](context.Background(), s, "WatchHostWorkspace", gone, procedure,
		connect.NewRequest(&zettelv1.WatchHostWorkspaceRequest{Workspace: ref()}), discardSink[zettelv1.WatchHostWorkspaceResponse]{}, func() { accepted = true })

	// Assert
	if !errors.Is(err, errTargetGone) || accepted {
		t.Fatalf("pipeStream = %v (accepted %v), want errTargetGone and nothing accepted", err, accepted)
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: "daemon.server.forward",
		Message: "the daemon a stream was forwarded to no longer accepts connections"}); !ok {
		t.Fatalf("records = %v, want the refused stream recorded", log.Records())
	}
}

// discardSink is a stream sink that keeps nothing.
type discardSink[Resp any] struct{}

func (discardSink[Resp]) Send(*Resp) error { return nil }

// TestAForwardedRefusalKeepsTheMetadataAClientReads sends each error the far
// daemon can answer through both forwarding paths, over the wire to a client.
func TestAForwardedRefusalKeepsTheMetadataAClientReads(t *testing.T) {
	type entry struct{ key, value string }
	tests := []struct {
		name string
		set  []entry
		want []entry
	}{
		{name: "the successor", set: []entry{{SuccessorHeader, "127.0.0.1:7"}}, want: []entry{{SuccessorHeader, "127.0.0.1:7"}}},
		{name: "the refusal's address", set: []entry{{RefusalAddressKey, "127.0.0.1:8"}}, want: []entry{{RefusalAddressKey, "127.0.0.1:8"}}},
		{name: "a withheld stream", set: []entry{{WithheldHeader, "1"}}, want: []entry{{WithheldHeader, "1"}}},
		{name: "none"},
		{
			name: "a plain response header beside one that is read",
			set:  []entry{{"X-Plain", "not a client's"}, {SuccessorHeader, "127.0.0.1:7"}},
			want: []entry{{SuccessorHeader, "127.0.0.1:7"}},
		},
	}
	paths := []struct {
		name string
		call func(t *testing.T, refusal error) error
	}{
		{name: "unary", call: func(t *testing.T, refusal error) error {
			_, forwarded := unaryPair(t, func(context.Context, *statusRequest) (*statusResponse, error) { return nil, refusal })
			_, err := forwarded.CallUnary(context.Background(), connect.NewRequest(&zettelv1.GetWorkspaceStatusRequest{Workspace: ref()}))
			return err
		}},
		{name: "stream", call: func(t *testing.T, refusal error) error {
			_, forwarded := streamPair(t, forwardingServer(), func(context.Context, *watchRequest, *watchStream) error { return refusal })
			stream, err := forwarded.CallServerStream(context.Background(), connect.NewRequest(&zettelv1.WatchHostWorkspaceRequest{Workspace: ref()}))
			if err != nil {
				return err
			}
			defer stream.Close()
			for stream.Receive() {
			}
			return stream.Err()
		}},
	}
	for _, path := range paths {
		for _, tt := range tests {
			t.Run(path.name+"/"+tt.name, func(t *testing.T) {
				// Arrange.
				refusal := failure(t)
				for _, e := range tt.set {
					refusal.Meta().Set(e.key, e.value)
				}

				// Act.
				err := path.call(t, refusal)

				// Assert: what an error carries besides, and the metadata.
				if got, want := spokenError(t, err), spokenError(t, refusal); got != want {
					t.Fatalf("the client read %s, want %s", got, want)
				}
				var read *connect.Error
				if !errors.As(err, &read) {
					t.Fatalf("the client read %v, want an rpc error", err)
				}
				var got []entry
				for _, key := range append([]string{"X-Plain"}, refusalMetadata...) {
					for _, value := range read.Meta().Values(key) {
						got = append(got, entry{key, value})
					}
				}
				if !slices.Equal(got, tt.want) {
					t.Fatalf("the client read the metadata %v, want %v", got, tt.want)
				}
			})
		}
	}
}

// TestRelayedErrorLeavesAnErrorMadeHereAsItIs: only an error off the wire is
// made anew.
func TestRelayedErrorLeavesAnErrorMadeHereAsItIs(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "none"},
		{name: "an rpc error", err: failure(t)},
		{name: "a wrapped rpc error", err: fmt.Errorf("relay: %w", failure(t))},
		{name: "a plain error", err: errors.New("the dial ended")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := relayedError(tt.err)

			// Assert.
			if got != tt.err {
				t.Fatalf("relayedError = %v, want the very error it was given, %v", got, tt.err)
			}
		})
	}
}

// TestAForwardedModelChangeIsHandedBackAtThePromotion pins that a model change
// this daemon forwarded is not held to its answer once the successor accepts:
// its caller is told to repeat it there.
func TestAForwardedModelChangeIsHandedBackAtThePromotion(t *testing.T) {
	// Arrange: the successor's compaction runs until the forward is cut.
	there, _ := setModelHarness(t)
	there.Turns.entered = make(chan struct{})
	there.Turns.release = make(chan struct{})
	t.Cleanup(func() { close(there.Turns.release) })
	target := hostOf(t, there)
	log := dlog.NewTestLogger()
	here := newHarness(t, func(d *Deps) {
		d.Log = surfacesInto(log)
		d.Ownership = &fakeOwnership{standing: workspaceapi.StandingTransferringAway}
		d.SuccessorAddress = func() string { return target }
	})
	type answer struct {
		resp *connect.Response[zettelv1.SetWorkspaceModelResponse]
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		resp, err := here.Unmarked.SetWorkspaceModel(context.Background(), connect.NewRequest(&zettelv1.SetWorkspaceModelRequest{
			Workspace: ref(), Requester: userRequester(), Model: &conversationv1.AgentModel{Name: "opus"}, IdempotencyKey: "key-1"}))
		answered <- answer{resp, err}
	}()
	<-there.Turns.entered

	// Act
	here.Server.(*server).EndPageStreams()

	// Assert
	got := <-answered
	if got.err != nil || got.resp.Msg.GetError().GetTransferringAway() == nil {
		t.Fatalf("SetWorkspaceModel = %v, %v; want transferring_away", got.resp, got.err)
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: "SetWorkspaceModel", Message: "answered a typed refusal"}); !ok {
		t.Fatalf("records = %+v, want the hand-back at INFO", log.Records())
	}
}
