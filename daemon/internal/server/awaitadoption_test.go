package server

import (
	"context"
	"errors"
	"slices"
	"testing"

	"connectrpc.com/connect"

	"zettel/daemon/internal/workspaceapi"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// adoptionCases are the standings a page's call may find its workspace in when
// it is served here.
var adoptionCases = []struct {
	name       string
	standing   workspaceapi.Standing
	reached    workspaceapi.Standing
	awaitErr   error
	wantAwaits int
	wantServed bool
}{
	{name: "a workspace served here is served at once", standing: workspaceapi.StandingOwned, wantServed: true},
	{name: "one being adopted is served once adopted", standing: workspaceapi.StandingNotYetAdopted, reached: workspaceapi.StandingOwned, wantAwaits: 1, wantServed: true},
	{name: "one never adopted is refused", standing: workspaceapi.StandingNotYetAdopted, reached: workspaceapi.StandingNotYetAdopted, awaitErr: errors.New("the bound fired"), wantAwaits: 1},
}

// TestAFeedOpenWaitsOutAnAdoptionUnderWay pins that a page reopening its feed
// the moment the successor accepts is never refused for a workspace the
// successor is still adopting (2026-12-25 16:55:55).
func TestAFeedOpenWaitsOutAnAdoptionUnderWay(t *testing.T) {
	for _, tt := range adoptionCases {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			owner := &adoptingOwnership{fakeOwnership: fakeOwnership{standing: tt.standing}, reached: tt.reached, awaitErr: tt.awaitErr}
			h := newHarness(t, func(d *Deps) { d.Ownership = owner })
			h.Feed.page = page()
			h.Feed.token = &zettelv1.FeedWatchToken{Value: "ft-1", Instance: string(testInstance)}

			// Act
			resp, err := h.Client.OpenFeed(context.Background(), connect.NewRequest(&zettelv1.OpenFeedRequest{Workspace: ref()}))

			// Assert
			if err != nil {
				t.Fatalf("OpenFeed: %v", err)
			}
			if owner.awaits != tt.wantAwaits {
				t.Fatalf("awaits = %d, want %d", owner.awaits, tt.wantAwaits)
			}
			if served := resp.Msg.GetSuccess() != nil; served != tt.wantServed {
				t.Fatalf("answer = %v, want served %v", resp.Msg, tt.wantServed)
			}
			if !tt.wantServed && resp.Msg.GetError().GetNotYetAdopted() == nil {
				t.Fatalf("answer = %v, want not_yet_adopted", resp.Msg)
			}
		})
	}
}

// childAdoption is the ownership of a child being adopted here, drawn in the
// page of a workspace another daemon still serves.
type childAdoption struct {
	fakeOwnership
	child   ids.WorkspaceID
	adopted bool
	awaited []ids.WorkspaceID
}

func (o *childAdoption) Standing(_ context.Context, ws ids.WorkspaceID) (workspaceapi.Standing, error) {
	if ws == o.child && o.adopted {
		return workspaceapi.StandingOwned, nil
	}
	return workspaceapi.StandingNotYetAdopted, nil
}

func (o *childAdoption) AwaitAdopted(_ context.Context, ws ids.WorkspaceID) (workspaceapi.Standing, error) {
	o.awaited = append(o.awaited, ws)
	o.adopted = o.adopted || ws == o.child
	return o.Standing(context.Background(), ws)
}

// TestAChildsFeedOpenWaitsOutTheChildsAdoption pins whose adoption an open
// waits for: the workspace the feed belongs to, never the page's own, which
// the open only names and another daemon may serve.
func TestAChildsFeedOpenWaitsOutTheChildsAdoption(t *testing.T) {
	// Arrange
	owner := &childAdoption{child: "ws-child"}
	h := newHarness(t, func(d *Deps) { d.Ownership = owner })
	registerChild(h, "ws-child", testWorkspaceID)
	h.Feed.page = page()
	h.Feed.token = &zettelv1.FeedWatchToken{Value: "ft-1", Instance: string(testInstance)}

	// Act
	resp, err := h.Client.OpenFeed(context.Background(),
		connect.NewRequest(&zettelv1.OpenFeedRequest{Workspace: ref(), Feed: childRowID("ws-child")}))

	// Assert
	if err != nil {
		t.Fatalf("OpenFeed: %v", err)
	}
	if want := []ids.WorkspaceID{"ws-child"}; !slices.Equal(owner.awaited, want) {
		t.Fatalf("awaited the adoption of %v, want %v", owner.awaited, want)
	}
	if resp.Msg.GetSuccess() == nil {
		t.Fatalf("answer = %v, want the child's feed opened", resp.Msg)
	}
}

// TestAPageSubscriptionWaitsOutAnAdoptionUnderWay pins the same for the
// page's subscriptions, which it makes again under its next attachment.
func TestAPageSubscriptionWaitsOutAnAdoptionUnderWay(t *testing.T) {
	for _, tt := range adoptionCases {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			owner := &adoptingOwnership{fakeOwnership: fakeOwnership{standing: tt.standing}, reached: tt.reached, awaitErr: tt.awaitErr}
			h := newHarness(t, func(d *Deps) { d.Ownership = owner })
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			attachPageStream(t, h, ctx, "page-1")

			// Act
			resp, err := h.Client.SubscribePage(ctx, connect.NewRequest(&zettelv1.SubscribePageRequest{
				Page: "page-1", Subscription: "footer-1",
				Request: &zettelv1.SubscribePageRequest_Footer{Footer: &zettelv1.WatchFooterRequest{Workspace: ref()}},
			}))

			// Assert
			if owner.awaits != tt.wantAwaits {
				t.Fatalf("awaits = %d, want %d", owner.awaits, tt.wantAwaits)
			}
			if served := err == nil && resp.Msg.GetSuccess().GetSubscribed() != nil; served != tt.wantServed {
				t.Fatalf("SubscribePage = (%v, %v), want served %v", resp, err, tt.wantServed)
			}
		})
	}
}

// TestAwaitingAnAdoptionRecordsHowItEnded pins the wait's one record, and that
// a standing that cannot be read awaits nothing: the resolution reports it.
func TestAwaitingAnAdoptionRecordsHowItEnded(t *testing.T) {
	tests := []struct {
		name        string
		owner       *adoptingOwnership
		wantAwaits  int
		wantMessage string
	}{
		{name: "an adoption that landed", owner: &adoptingOwnership{fakeOwnership: fakeOwnership{standing: workspaceapi.StandingNotYetAdopted}, reached: workspaceapi.StandingOwned},
			wantAwaits: 1, wantMessage: "a call that arrived while its workspace was being adopted waited for the adoption"},
		{name: "an adoption that did not land", owner: &adoptingOwnership{fakeOwnership: fakeOwnership{standing: workspaceapi.StandingNotYetAdopted}, awaitErr: errors.New("the bound fired")},
			wantAwaits: 1, wantMessage: "a call waited on its workspace's adoption, which did not land; its workspace's standing answers it"},
		{name: "a standing that cannot be read", owner: &adoptingOwnership{fakeOwnership: fakeOwnership{standing: workspaceapi.StandingNotYetAdopted, err: errors.New("no standing")}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			h := newHarness(t, func(d *Deps) {
				d.Ownership = tt.owner
				d.Log = surfacesInto(log)
			})

			// Act
			h.Server.(*server).awaitAdoptionUnderWay(context.Background(), "OpenFeed", testWorkspaceID)

			// Assert
			if tt.owner.awaits != tt.wantAwaits {
				t.Fatalf("awaits = %d, want %d", tt.owner.awaits, tt.wantAwaits)
			}
			_, recorded := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: opAwaitAdoption, Message: tt.wantMessage})
			if recorded != (tt.wantMessage != "") {
				t.Fatalf("records = %+v, want %q", log.Records(), tt.wantMessage)
			}
		})
	}
}

// failingPageSink is a page's stream whose client has gone.
type failingPageSink struct{ err error }

func (f failingPageSink) Send(*zettelv1.WatchPageResponse) error { return f.err }

// TestAStandingEndingSaysWhetherItWasSent pins the evidence a page that
// missed its ending is diagnosed from.
func TestAStandingEndingSaysWhetherItWasSent(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "a client that took it", want: true},
		{name: "a client that left", err: errors.New("the client went away")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			sent := sendStandingEnding("WatchPage", dlog.NewTestLogger(), failingPageSink{err: tt.err}, pageEnding())

			// Assert
			if sent != tt.want {
				t.Fatalf("sent = %v, want %v", sent, tt.want)
			}
		})
	}
}
