package workspacesubs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/state/noticestate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

const (
	endedWords       = "so this subscription ended with this notice"
	unsubscribeWords = "zettel workspace unsubscribe"
	endedRecord      = "ended a subscription to a finished workspace, of which nothing more is left to tell"
)

// finishedAs has the followed workspace finished as OUTCOME, with SUBSCRIBERS'
// stored subscriptions there to end.
func (f *fixture) finishedAs(outcome workspacestate.FinishOutcome, subscribers ...ids.WorkspaceID) {
	f.standing.finished = map[ids.WorkspaceID]*workspacestate.Finish{followed: {Outcome: outcome}}
	f.followings.ends = subscribers
}

// ended answers the subscriber and outcome of each ending recorded.
func (f *fixture) ended() []string {
	var out []string
	for _, r := range f.logs.Records() {
		if r.Message == endedRecord && r.Level == "info" {
			out = append(out, r.Context["subscriber"].(string)+" "+r.Context["outcome"].(string))
		}
	}
	return out
}

func judgedAs(deployed bool, outcome string) mergeapi.DeployJudgment {
	return mergeapi.DeployJudgment{Repo: "repo", Landed: []ids.WorkspaceID{followed}, Deployed: deployed, Outcome: outcome}
}

func TestASubscriptionEndsWithTheLastEdgeOfItsFinishedWorkspace(t *testing.T) {
	const both = 2
	tests := []struct {
		name    string
		outcome workspacestate.FinishOutcome
		// still is whether an edge of the landing is still to come, as each
		// delivered edge asks.
		still  []bool
		awaits bool
		report func(s *Service)
		// wantNotices are the subscriber's notices, the last of which says the
		// subscription ended.
		wantNotices int
	}{
		{name: "finished delivered", outcome: workspacestate.OutcomeDelivered, wantNotices: 1,
			report: func(s *Service) { s.Finished(workspacestate.Workspace{ID: followed}, workspacestate.OutcomeDelivered) }},
		{name: "finished abandoned", outcome: workspacestate.OutcomeAbandoned, wantNotices: 1,
			report: func(s *Service) { s.Finished(workspacestate.Workspace{ID: followed}, workspacestate.OutcomeAbandoned) }},
		{name: "landed with no deploy to wait for, as into a parent: it stands at the finish and ends once it left its line", outcome: workspacestate.OutcomeLanded,
			still: []bool{true, false}, wantNotices: both, report: func(s *Service) {
				s.Finished(workspacestate.Workspace{ID: followed}, workspacestate.OutcomeLanded)
				s.Landed(followed)
			}},
		{name: "landed with a deploy pending that rolled out", outcome: workspacestate.OutcomeLanded,
			still: []bool{true, true, false}, awaits: true, wantNotices: both, report: func(s *Service) {
				s.Finished(workspacestate.Workspace{ID: followed}, workspacestate.OutcomeLanded)
				s.Landed(followed)
				s.DeployJudged(judgedAs(true, "finished"))
			}},
		{name: "landed with a deploy pending that failed", outcome: workspacestate.OutcomeLanded,
			still: []bool{true, true, false}, awaits: true, wantNotices: both, report: func(s *Service) {
				s.Finished(workspacestate.Workspace{ID: followed}, workspacestate.OutcomeLanded)
				s.Landed(followed)
				s.DeployJudged(judgedAs(false, "stopped_short"))
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture()
			f.finishedAs(tt.outcome, watcherA)
			f.judging.still, f.judging.awaits = tt.still, tt.awaits
			f.subs.subs = []noticestate.WorkspaceSubscription{subscribed(watcherA, noticestate.WorkspaceEventFinished, noticestate.WorkspaceEventDeployed)}

			// Act
			tt.report(f.s)
			f.deliverAll()

			// Assert: ended once, after the last notice, which alone says so.
			if len(f.prompts.got) != tt.wantNotices || !slices.Equal(f.followings.asked, []ids.WorkspaceID{followed}) || f.followings.sent != tt.wantNotices {
				t.Fatalf("submitted %+v; ended %v after %d notices; want %d notices, then the end", f.prompts.got, f.followings.asked, f.followings.sent, tt.wantNotices)
			}
			for i, got := range f.prompts.got {
				last := i == len(f.prompts.got)-1
				if strings.Contains(got.text, endedWords) != last || strings.Contains(got.text, unsubscribeWords) == last {
					t.Errorf("notice %d of %d = %q; want only the last to say the subscription ended", i+1, len(f.prompts.got), got.text)
				}
			}
			if want := []string{string(watcherA) + " " + tt.outcome.String()}; !slices.Equal(f.ended(), want) {
				t.Errorf("recorded endings %v, want %v", f.ended(), want)
			}
		})
	}
}

func TestASubscriptionEndsWhoeverWasToldTheLastEdge(t *testing.T) {
	tests := []struct {
		name     string
		subs     []noticestate.WorkspaceSubscription
		arrange  func(f *fixture)
		wantTold int
	}{
		{name: "it did not ask for the last edge", subs: []noticestate.WorkspaceSubscription{subscribed(watcherA, noticestate.WorkspaceEventTurnEnded)}},
		{name: "its subscriber's own finish stands", subs: []noticestate.WorkspaceSubscription{subscribed(watcherA, noticestate.WorkspaceEventFinished)}, arrange: func(f *fixture) {
			f.records.byID = map[ids.WorkspaceID]workspacestate.Workspace{watcherA: {ID: watcherA, FinishRequest: &workspacestate.FinishRequest{By: workspacestate.FinishByUser, Outcome: workspacestate.OutcomeDelivered}}}
		}},
		{name: "its notice could not be composed", subs: []noticestate.WorkspaceSubscription{subscribed(watcherA, noticestate.WorkspaceEventFinished)}, arrange: func(f *fixture) {
			f.briefErr = errors.New("no brief")
		}},
		{name: "several subscribers at once", wantTold: 1, subs: []noticestate.WorkspaceSubscription{
			subscribed(watcherA, noticestate.WorkspaceEventTurnEnded), subscribed(watcherB, noticestate.WorkspaceEventFinished)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture()
			var want []string
			var subscribers []ids.WorkspaceID
			for _, sub := range tt.subs {
				subscribers = append(subscribers, sub.Subscriber)
				want = append(want, string(sub.Subscriber)+" delivered")
			}
			f.finishedAs(workspacestate.OutcomeDelivered, subscribers...)
			f.subs.subs = tt.subs
			if tt.arrange != nil {
				tt.arrange(f)
			}

			// Act
			f.s.Finished(workspacestate.Workspace{ID: followed}, workspacestate.OutcomeDelivered)
			f.deliverAll()

			// Assert
			if len(f.prompts.got) != tt.wantTold || !slices.Equal(f.ended(), want) {
				t.Fatalf("told %+v, ended %v; want %d told and %v ended", f.prompts.got, f.ended(), tt.wantTold, want)
			}
		})
	}
}

func TestASubscriptionStands(t *testing.T) {
	finish := func(s *Service) {
		s.Finished(workspacestate.Workspace{ID: followed}, workspacestate.OutcomeDelivered)
	}
	tests := []struct {
		name    string
		arrange func(f *fixture)
		report  func(s *Service)
		// wantError is the ERROR a failed question is recorded with.
		wantError string
	}{
		{name: "its workspace landed and stays open", arrange: func(f *fixture) { f.standing.finished = nil }, report: func(s *Service) { s.Landed(followed) }},
		{name: "its workspace was evicted", arrange: func(f *fixture) { f.standing.finished = nil }, report: func(s *Service) { s.Evicted(followed, "failed") }},
		{name: "its workspace was opened again before the finish was told", arrange: func(f *fixture) { f.standing.finished = nil }, report: finish},
		{name: "the landing's deploy is still to end", arrange: func(f *fixture) { f.judging.still = []bool{true} }, report: finish},
		{name: "this daemon does not write the state alone", arrange: func(f *fixture) { f.s.deps.Promoted = make(chan struct{}) }, report: finish},
		{name: "whether its workspace finished cannot be read", arrange: func(f *fixture) { f.standing.err = errors.New("disk gone") }, report: finish,
			wantError: "could not read whether the followed workspace has anything left to tell; its subscriptions stand until the next daemon looks again"},
		{name: "whether the landing is still to tell cannot be read", arrange: func(f *fixture) { f.judging.stillErr = errors.New("registry down") }, report: finish,
			wantError: "could not read whether the followed workspace has anything left to tell; its subscriptions stand until the next daemon looks again"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture()
			f.finishedAs(workspacestate.OutcomeDelivered, watcherA)
			f.subs.subs = []noticestate.WorkspaceSubscription{subscribed(watcherA, noticestate.WorkspaceEventFinished, noticestate.WorkspaceEventDeployed, noticestate.WorkspaceEventEvicted)}
			tt.arrange(f)

			// Act
			tt.report(f.s)
			f.deliverAll()

			// Assert: the edge is told as any other.
			if len(f.followings.asked) != 0 || len(f.ended()) != 0 {
				t.Fatalf("ended %v (recorded %v), want nothing ended", f.followings.asked, f.ended())
			}
			if len(f.prompts.got) != 1 || !strings.Contains(f.prompts.got[0].text, unsubscribeWords) {
				t.Fatalf("submitted = %+v, want one notice saying how to unsubscribe", f.prompts.got)
			}
			if _, ok := dlog.FindRecord(f.logs.Records(), dlog.RecordQuery{Level: "error", Operation: op, Message: tt.wantError}); tt.wantError != "" && !ok {
				t.Fatalf("records = %+v, want the failure at ERROR", f.logs.Records())
			}
		})
	}
}

func TestAnEdgeWaitingBehindTheFinishIsToldBeforeTheSubscriptionEnds(t *testing.T) {
	// Arrange: a turn of the finished workspace ended just after its finish.
	f := newFixture()
	f.finishedAs(workspacestate.OutcomeAbandoned, watcherA)
	f.subs.subs = []noticestate.WorkspaceSubscription{subscribed(watcherA, noticestate.WorkspaceEventFinished, noticestate.WorkspaceEventTurnEnded)}

	// Act
	f.s.Finished(workspacestate.Workspace{ID: followed}, workspacestate.OutcomeAbandoned)
	f.s.TurnEnded(followed)
	f.s.TurnEnded("ws-unrelated")
	f.deliverAll()

	// Assert
	if len(f.followings.asked) != 1 || f.followings.sent != 2 {
		t.Fatalf("ended %v after %d notices, want once after both", f.followings.asked, f.followings.sent)
	}
}

func TestAnEndThatFailsIsRecordedAndEndsNothing(t *testing.T) {
	// Arrange
	f := newFixture()
	f.finishedAs(workspacestate.OutcomeDelivered)
	f.followings.endErr = errors.New("disk full")

	// Act
	f.s.Finished(workspacestate.Workspace{ID: followed}, workspacestate.OutcomeDelivered)
	f.deliverAll()

	// Assert
	record, ok := dlog.FindRecord(f.logs.Records(), dlog.RecordQuery{Level: "error", Operation: op, Message: "could not end the subscriptions to a finished workspace; they stand until the next daemon ends them"})
	if !ok || record.Context["outcome"] != "delivered" || record.Context[dlog.KeyWorkspaceID] != string(followed) || len(f.ended()) != 0 {
		t.Fatalf("records = %+v, want the failed end at ERROR and none ended", f.logs.Records())
	}
}

func TestTheParentsLastNoticeIsStillWordedForAParent(t *testing.T) {
	// Arrange
	sub := noticestate.WorkspaceSubscription{ParentFollows: true}

	// Act
	stop := NoticeValues(noticestate.WorkspaceEventFinished, "delivered", []string{"s"}, idleStatus(), sub, true)["stop"]

	// Assert: a parent holds no stored subscription to end.
	if strings.Contains(stop, endedWords) || !strings.Contains(stop, "Act on the conclusion") {
		t.Fatalf("stop = %q, want the parent's own words", stop)
	}
}

func TestADaemonEndsWhatWasLeftStandingAsItComesToWriteAlone(t *testing.T) {
	const stale, open = ids.WorkspaceID("ws-stale"), ids.WorkspaceID("ws-open")
	stored := []noticestate.WorkspaceSubscription{
		{Subscriber: watcherA, Followed: stale}, {Subscriber: watcherB, Followed: stale}, {Subscriber: watcherA, Followed: open}}
	tests := []struct {
		name string
		// still is whether the stale one's landing awaits its deploy's end.
		still     bool
		wantAsked []ids.WorkspaceID
	}{
		{name: "a finished workspace's end, an open one's stand", wantAsked: []ids.WorkspaceID{stale}},
		{name: "a landing awaiting its deploy keeps its subscribers", still: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a finish recorded before outcomes were.
			f := newFixture()
			f.standing.finished = map[ids.WorkspaceID]*workspacestate.Finish{stale: nil}
			f.followings.stored, f.followings.ends = stored, []ids.WorkspaceID{watcherA, watcherB}
			f.judging.still = []bool{tt.still}

			// Act
			f.deliverAll()

			// Assert
			if !slices.Equal(f.followings.asked, tt.wantAsked) || len(f.prompts.got) != 0 {
				t.Fatalf("ended %v, told %+v; want %v ended and nobody told", f.followings.asked, f.prompts.got, tt.wantAsked)
			}
			var want []string
			if len(tt.wantAsked) > 0 {
				want = []string{string(watcherA) + " unrecorded", string(watcherB) + " unrecorded"}
			}
			if !slices.Equal(f.ended(), want) {
				t.Fatalf("recorded endings %v, want %v", f.ended(), want)
			}
		})
	}
}

func TestTheSweepWaitsUntilThisDaemonWritesAlone(t *testing.T) {
	// Arrange: a daemon beside the one it takes over from.
	f := newFixture()
	alone := make(chan struct{})
	f.s.deps.Promoted = alone
	f.finishedAs(workspacestate.OutcomeDelivered, watcherA)
	f.followings.stored = []noticestate.WorkspaceSubscription{{Subscriber: watcherA, Followed: followed}}
	swept := make(chan struct{})
	f.s.deps.Followings = sweptFollowings{f.followings, swept}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.s.Run(ctx, f.prompts); close(done) }()

	// Act
	close(alone)
	<-swept
	cancel()
	<-done

	// Assert
	if !slices.Equal(f.followings.asked, []ids.WorkspaceID{followed}) {
		t.Fatalf("ended %v, want the finished workspace's", f.followings.asked)
	}
}

// sweptFollowings says when the sweep has read the stored subscriptions.
type sweptFollowings struct {
	*fakeFollowings
	read chan struct{}
}

func (s sweptFollowings) WorkspaceSubscriptions(ctx context.Context) ([]noticestate.WorkspaceSubscription, error) {
	defer close(s.read)
	return s.fakeFollowings.WorkspaceSubscriptions(ctx)
}

func TestASweepThatCannotReadTheSubscriptionsIsRecorded(t *testing.T) {
	// Arrange
	f := newFixture()
	f.followings.readErr = errors.New("disk gone")

	// Act
	f.deliverAll()

	// Assert
	if _, ok := dlog.FindRecord(f.logs.Records(), dlog.RecordQuery{Level: "error", Operation: op, Message: "could not read the stored subscriptions; those to finished workspaces stand until the next daemon ends them"}); !ok || len(f.followings.asked) != 0 {
		t.Fatalf("records = %+v, ended %v; want the failure at ERROR and nothing ended", f.logs.Records(), f.followings.asked)
	}
}

func TestASweepAskedForAfterTheNotifierStoppedIsRecorded(t *testing.T) {
	// Arrange
	f := newFixture()
	f.deliverAll()

	// Act: a second life of the loop finds it stopped.
	f.s.sweepOnceAlone(context.Background())()

	// Assert
	if _, ok := dlog.FindRecord(f.logs.Records(), dlog.RecordQuery{Level: "info", Operation: op, Message: "the daemon stood down as it came to write the state alone; the next one ends the subscriptions to finished workspaces"}); !ok {
		t.Fatalf("records = %+v, want the sweep left to the next daemon", f.logs.Records())
	}
}
