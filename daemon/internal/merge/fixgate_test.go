package merge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/state/deploystate"
	frontendv1 "zettel/proto/frontend/v1"

	"google.golang.org/protobuf/proto"

	"zettel/testrun/roster"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/leadlanding"
	"zettel/daemon/internal/testcases"
)

// landingBubblesOf answers every landing bubble WS's feed was drawn, in order.
func landingBubblesOf(h *harness, ws ids.WorkspaceID) []synthesized {
	h.feed.mu.Lock()
	defer h.feed.mu.Unlock()
	var out []synthesized
	for _, r := range h.feed.rows {
		if r.WS == ws && r.Row.GetActivity().GetLanding() != nil {
			out = append(out, r)
		}
	}
	return out
}

// lastLanding answers the last landing bubble the lead's feed was drawn.
func lastLanding(t *testing.T, h *harness) *frontendv1.FeedLanding {
	t.Helper()
	rows := landingBubblesOf(h, "ws-fixer")
	if len(rows) == 0 {
		t.Fatal("no landing bubble was drawn")
	}
	return rows[len(rows)-1].Row.GetActivity().GetLanding()
}

// fixGateCards answers the newest gate attempt of every landing bubble WS's
// feed was drawn, in order, with their row ids.
func fixGateCards(h *harness, ws ids.WorkspaceID) ([]*frontendv1.FeedFixGate, []string) {
	var cards []*frontendv1.FeedFixGate
	var rows []string
	for _, r := range landingBubblesOf(h, ws) {
		tabs := r.Row.GetActivity().GetLanding().GetTabs()
		if card := tabs[len(tabs)-1].GetTesting(); card != nil {
			cards = append(cards, card)
			rows = append(rows, r.Row.GetId().GetValue())
		}
	}
	return cards, rows
}

const fixGateOutput = "[zettel-tests] daemon: starting\n[zettel-tests] daemon: passed in 2s\n"

func TestTheLeadsGateIsDrawnInItsFeedAsItRuns(t *testing.T) {
	tests := []struct {
		name        string
		run         scriptedRun
		wantOutcome string
		wantSummary string
	}{
		{name: "a passing gate settles its card passed", run: scriptedRun{Output: fixGateOutput, Code: 0}, wantOutcome: "succeeded"},
		{name: "a failing gate settles its card failed, saying the fix goes back to work",
			run: scriptedRun{Output: "[zettel-tests] daemon: starting\n[zettel-tests] daemon: FAILED in 2s\n", Code: 1}, wantOutcome: "failed",
			wantSummary: "the suite failed (exit 1); the fix goes back to work"},
		{name: "a gate that could not run settles its card failed, saying so", run: scriptedRun{Code: 127}, wantOutcome: "failed",
			wantSummary: "the gate did not run"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			h.runner.runs = []scriptedRun{tt.run}

			// Act
			_ = h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

			// Assert: drawn live first, settled last, on one row of attempt 1.
			cards, rows := fixGateCards(h, "ws-fixer")
			if len(cards) < 2 || cards[0].GetLive() == nil || rows[0] != rows[len(rows)-1] {
				t.Fatalf("cards %v on rows %v; want a live card, then its settling, on one row", cards, rows)
			}
			last := cards[len(cards)-1]
			if last.GetHead().GetLabel().GetText() != "testing" || last.GetHead().GetAttempt() != 1 || last.GetHead().GetMaxAttempts() != MaxFixAttempts {
				t.Fatalf("head %v; want testing, attempt 1 of %d", last.GetHead(), MaxFixAttempts)
			}
			settled := last.GetSettled()
			if settled == nil || (tt.wantOutcome == "succeeded") != (settled.GetSucceeded() != nil) ||
				!strings.HasPrefix(settled.GetFailed().GetSummary(), tt.wantSummary) {
				t.Fatalf("settled %v; want %s with %q", settled, tt.wantOutcome, tt.wantSummary)
			}
		})
	}
}

func TestTheLeadsGateCardDrawsTheRunsSuitesAndLinksItsLog(t *testing.T) {
	// Arrange
	h := finishing(t)
	h.runner.runs = []scriptedRun{{Output: fixGateOutput, Code: 0}}

	// Act
	if err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch); err != nil {
		t.Fatal(err)
	}

	// Assert
	cards, _ := fixGateCards(h, "ws-fixer")
	last := cards[len(cards)-1].GetOutput()
	// The attempt runs the full suite, so its card lists every suite a full
	// run runs: the one the scripted run passed, and every other still
	// waiting, and never a coverage-only or named-only suite.
	if len(last.GetSuites()) != len(fullRunSuites(t)) {
		t.Fatalf("suites %v; want every suite of the full run listed", last.GetSuites())
	}
	for _, suite := range last.GetSuites() {
		if s, _ := roster.Lookup(suite.GetName()); s.Runs != roster.RunsAlways {
			t.Fatalf("the card lists %q, which a full run does not run", suite.GetName())
		}
	}
	for _, suite := range last.GetSuites() {
		if suite.GetName() == "daemon" && suite.GetPassed() == nil || suite.GetName() != "daemon" && suite.GetWaiting() == nil {
			t.Fatalf("suites %v; want the daemon suite passed and every other waiting", last.GetSuites())
		}
	}
	if last.GetLog().GetToken().GetValue() != "ws-fixer/1" {
		t.Fatalf("log %v; want the settled card linking the attempt's log", last.GetLog())
	}
}

// THE TWO GATES READ A RUN ALIKE: the same lines draw the same suites in a
// queue merge's tests tab and in a lead's fix gate card, since both read
// them through suiteTracker.
func TestBothGatesReadARunsLinesThroughOneTracker(t *testing.T) {
	// Arrange
	h := newHarness(t)
	queue := &gateRun{r: &run{o: h.o, ws: theWorkspace}, tracker: newSuiteTracker(h.o.nowMS, nil)}
	card := &fixGateRun{o: h.o, tracker: newSuiteTracker(h.o.nowMS, nil), fields: dlog.Context{}}
	card.f.Workspace = "ws-fixer"

	// Act
	for _, line := range strings.Split(strings.TrimSuffix(fixGateOutput, "\n"), "\n") {
		queue.tracker.take(line)
		card.line(line)
	}

	// Assert
	if !proto.Equal(queue.tracker.view(nil), card.tracker.view(nil)) {
		t.Fatalf("queue gate %v, fix gate %v; want one view of one run", queue.tracker.view(nil), card.tracker.view(nil))
	}
}

func TestALineTheFixGateCannotReadIsRecordedUnderTheFinish(t *testing.T) {
	// Arrange
	h := newHarness(t)
	card := &fixGateRun{o: h.o, tracker: newSuiteTracker(h.o.nowMS, nil), fields: dlog.Context{dlog.KeyWorkspaceID: "ws-fixer"}}

	// Act
	card.line(strings.TrimSuffix(unreadableTotal, "\n"))

	// Assert
	rec, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "warn", Operation: opRemediationFinish, Message: errCountLine.Error()})
	if !ok || rec.Context[dlog.KeyWorkspaceID] != "ws-fixer" || rec.Context["line"] == "" {
		t.Fatalf("records = %v; want the line recorded at WARN under the finish", h.logs.Records())
	}
}

func TestRecordUnreadLine(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		wantLevel string
	}{
		{name: "an unreadable seat line is an ERROR", err: errors.Join(errSeatLine, errors.New("gremlins")), wantLevel: "error"},
		{name: "an uncountable line is a WARN", err: errors.Join(errCountLine, errors.New("too big")), wantLevel: "warn"},
		{name: "a line read is no record"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			recordUnreadLine(h.logs.Global(), "op.test", "the line", tt.err, dlog.Context{"round": 2})

			// Assert
			records := h.logs.Records()
			if tt.wantLevel == "" {
				if len(records) != 0 {
					t.Fatalf("records = %v; want none", records)
				}
				return
			}
			rec, ok := dlog.FindRecord(records, dlog.RecordQuery{Level: tt.wantLevel, Operation: "op.test"})
			if !ok || rec.Context["line"] != "the line" || rec.Context["round"] != 2 || rec.Context["error"] != tt.err.Error() {
				t.Fatalf("records = %v; want one %s carrying the line, the cause and the caller's fields", records, tt.wantLevel)
			}
		})
	}
}

func TestALeadsGateLogResolvesInItsOwnFeed(t *testing.T) {
	tests := []struct {
		name      string
		ws        ids.WorkspaceID
		write     bool
		wantErr   bool
		wantFound bool
	}{
		{name: "the lead's own log, on disk", ws: "ws-fixer", write: true, wantFound: true},
		{name: "the lead's own log, aged out", ws: "ws-fixer", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			path := h.o.fixGateLog(tt.ws, 1).path
			if tt.write {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("ok\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			got, err := h.o.TestLogPath(context.Background(), tt.ws, string(tt.ws)+"/1")

			// Assert
			if (err != nil) != tt.wantErr || (tt.wantFound && got != path) {
				t.Fatalf("TestLogPath = (%q, %v); want %q, error %v", got, err, path, tt.wantErr)
			}
		})
	}
}

func TestAWorkspaceThatIsNoLeadCannotResolveATokenNamingItself(t *testing.T) {
	// Arrange
	h := finishing(t)

	// Act
	_, err := h.o.TestLogPath(context.Background(), theWorkspace, string(theWorkspace)+"/1")

	// Assert
	var refusal *RefusalError
	if !errors.As(err, &refusal) || refusal.Arm != ArmUnknownMergeTestLog {
		t.Fatalf("TestLogPath = %v; want the token refused as no merge this feed draws", err)
	}
}

// EVERY GATE'S LOG HAS ONE SHAPE: a queue merge's and a lead's are named
// by testsLogOf, so each is resolved and pruned alike.
func TestEveryGatesLogIsNamedByOneShape(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	merge, lead := h.o.testLog("abc123", 2), h.o.fixGateLog("def456", 3)

	// Assert
	if merge != h.o.testsLogOf("abc123", 2) || lead != h.o.testsLogOf("def456", 3) {
		t.Fatalf("merge %+v, lead %+v; want both named by testsLogOf", merge, lead)
	}
	if !IsLog(filepath.Base(merge.path)) || !IsLog(filepath.Base(lead.path)) || lead.token != "def456/3" {
		t.Fatalf("merge %+v, lead %+v; want logs the retention pass knows, tokens key/round", merge, lead)
	}
}

func TestALaterAttemptsTabSaysItsNumber(t *testing.T) {
	for attempt, want := range map[int]string{1: "testing", 2: "testing 2"} {
		t.Run(want, func(t *testing.T) {
			// Act
			got := fixGateLabel(attempt)

			// Assert
			if got != want {
				t.Fatalf("fixGateLabel(%d) = %q, want %q", attempt, got, want)
			}
		})
	}
}

func TestEveryAttemptOfALandingIsATabOfOneBubble(t *testing.T) {
	// Arrange: the first gate fails, and the lead finishes again.
	h := finishing(t)
	h.runner.runs = []scriptedRun{{Output: "[zettel-tests] daemon: starting\n[zettel-tests] daemon: FAILED in 2s\n", Code: 1}, {Output: fixGateOutput, Code: 0}}
	_ = h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)
	if badge := lastLanding(t, h).GetHead().GetBadge().GetText(); badge != "fixing" {
		t.Fatalf("badge %q after a failed gate, want fixing", badge)
	}
	h.mu.Lock()
	h.now = h.now.Add(time.Minute)
	h.mu.Unlock()

	// Act
	_ = h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	rows := landingBubblesOf(h, "ws-fixer")
	for _, r := range rows {
		if r.Row.GetId().GetValue() != rows[0].Row.GetId().GetValue() {
			t.Fatal("the landing was drawn on two rows, want one")
		}
	}
	tabs := lastLanding(t, h).GetTabs()
	if len(tabs) != 2 || tabs[0].GetTesting().GetSettled().GetFailed() == nil || tabs[1].GetTesting().GetHead().GetAttempt() != 2 {
		t.Fatalf("tabs %v, want the failed attempt and then the second", tabs)
	}
}

func TestALandingIsHandedToItsDeployBeforeTheRolloutIsTold(t *testing.T) {
	// Arrange
	h := finishing(t)
	h.runner.runs = []scriptedRun{{Output: fixGateOutput, Code: 0}}
	var taken int64
	h.rollout.onLanded = func() { taken = h.landings.TakeLanded("ws-fixer") }

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	f := finishOf(t, h)
	if err != nil || f == nil || taken != f.LandingStartedAt.UnixMilli() {
		t.Fatalf("FinishRemediation = %v, the deploy took landing %d of finish %+v; want its own", err, taken, f)
	}
}

// landingWith begins ws-fixer's finish and draws GATE as its landing's attempt.
func landingWith(t *testing.T, h *harness, outcome any) deploystate.RemediationFinish {
	t.Helper()
	f, err := h.db.BeginRemediationFinish(context.Background(), deploystate.RemediationFinish{Workspace: "ws-fixer", Repo: deployCheckKey(h), StartedAt: deployStarted})
	if err != nil {
		t.Fatal(err)
	}
	g := &fixGateRun{o: h.o, f: f, attempt: 1, tracker: newSuiteTracker(h.o.nowMS, nil), fields: dlog.Context{}}
	card := &frontendv1.FeedFixGate{State: &frontendv1.FeedFixGate_Live{Live: &frontendv1.FeedMergeTabLive{StartedAtMs: 1}}}
	if outcome != nil {
		card = g.settled(outcome)
	}
	g.publish(card, false)
	return f
}

func TestEndFinishSettlesTheLandingItRemoves(t *testing.T) {
	// Arrange
	h := finishing(t)
	f := landingWith(t, h, &frontendv1.FeedMergeTabSettled_Succeeded{Succeeded: &frontendv1.FeedMergeTabSucceeded{}})

	// Act
	ended, err := h.o.endFinish(context.Background(), f, leadlanding.Deployed)

	// Assert
	if err != nil || !ended || finishOf(t, h) != nil {
		t.Fatalf("endFinish = (%v, %v), finish %+v; want it removed", ended, err, finishOf(t, h))
	}
	if l := lastLanding(t, h); l.GetSettled().GetSucceeded() == nil {
		t.Fatalf("landing %v, want it settled landed", l)
	}
}

func TestEndStoppedFinishSettlesTheLandingOnlyOfTheFinishItEnds(t *testing.T) {
	tests := []struct {
		name string
		// again is whether the lead finished again since the finish was judged.
		again bool
		live  bool
	}{
		{name: "the finish its lead stopped at is given up"},
		{name: "a finish made again goes on with the same landing", again: true, live: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a gate failed and sent the lead back to fix.
			h := finishing(t)
			ctx := context.Background()
			landingWith(t, h, &frontendv1.FeedMergeTabSettled_Failed{Failed: &frontendv1.FeedMergeTabFailed{Summary: "2 suites failed"}})
			if moved, _, err := h.db.SendRemediationBack(ctx, "ws-fixer", deploystate.RemediationGating, aSendBack, deployStarted); err != nil || !moved {
				t.Fatalf("SendRemediationBack = (%v, %v)", moved, err)
			}
			judged := *finishOf(t, h)
			if tt.again {
				if _, err := h.db.BeginRemediationFinish(ctx, deploystate.RemediationFinish{Workspace: "ws-fixer", Repo: deployCheckKey(h), StartedAt: deployStarted.Add(time.Minute)}); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			err := h.o.endStoppedFinish(ctx, judged, dlog.Context{dlog.KeyWorkspaceID: "ws-fixer"})

			// Assert
			l := lastLanding(t, h)
			if err != nil || (l.GetLive() != nil) != tt.live || (l.GetSettled().GetFailed() != nil) == tt.live {
				t.Fatalf("endStoppedFinish = %v, landing %v; want it live %v, else settled failed", err, l, tt.live)
			}
		})
	}
}

func TestADeployThatBeginsSettlesTheLandingOfAFinishThatStays(t *testing.T) {
	// Arrange: a chain's finish deploying, its deploy covering it.
	h := finishing(t)
	ctx := context.Background()
	landingWith(t, h, &frontendv1.FeedMergeTabSettled_Succeeded{Succeeded: &frontendv1.FeedMergeTabSucceeded{}})
	if _, err := h.db.AdvanceRemediationFinish(ctx, "ws-fixer", deploystate.RemediationGating, deploystate.RemediationDeploying, deployStarted); err != nil {
		t.Fatal(err)
	}
	coverLandings(t, h)

	// Act
	err := h.o.OweDeployChecks(ctx, deployStarted.Add(time.Minute))

	// Assert
	if err != nil || lastLanding(t, h).GetSettled().GetSucceeded() == nil {
		t.Fatalf("OweDeployChecks = %v, landing %v; want it settled landed", err, lastLanding(t, h))
	}
}

func TestEndStaleLandingsSettlesOnlyABubbleNoFinishIsUnderWayFor(t *testing.T) {
	tests := []struct {
		name    string
		outcome any
		after   func(t *testing.T, h *harness)
		want    string
	}{
		{name: "its finish is under way", outcome: &frontendv1.FeedMergeTabSettled_Succeeded{Succeeded: &frontendv1.FeedMergeTabSucceeded{}}, after: func(*testing.T, *harness) {}, want: "landing"},
		{name: "its finish was ended after its gate passed", outcome: &frontendv1.FeedMergeTabSettled_Succeeded{Succeeded: &frontendv1.FeedMergeTabSucceeded{}}, after: forgetFinish, want: "landed"},
		{name: "its finish was ended while its gate ran", after: forgetFinish, want: "failed"},
		{name: "its finish was deployed", outcome: &frontendv1.FeedMergeTabSettled_Succeeded{Succeeded: &frontendv1.FeedMergeTabSucceeded{}}, after: func(t *testing.T, h *harness) {
			if _, err := h.db.AdvanceRemediationFinish(context.Background(), "ws-fixer", deploystate.RemediationGating, deploystate.RemediationDeployed, deployStarted); err != nil {
				t.Fatal(err)
			}
		}, want: "landed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			landingWith(t, h, tt.outcome)
			tt.after(t, h)

			// Act
			err := h.o.endStaleLandings(context.Background(), nil)

			// Assert
			if got := lastLanding(t, h).GetHead().GetBadge().GetText(); err != nil || got != tt.want {
				t.Fatalf("endStaleLandings = %v, badge %q; want %q", err, got, tt.want)
			}
		})
	}
}

// forgetFinish removes ws-fixer's finish as a daemon that stopped before
// settling its bubble did.
func forgetFinish(t *testing.T, h *harness) {
	t.Helper()
	if _, err := h.db.EndRemediationFinish(context.Background(), "ws-fixer"); err != nil {
		t.Fatal(err)
	}
}

func TestEndStaleLandingsFailsLoudly(t *testing.T) {
	tests := []struct {
		name string
		fail func(h *harness)
		want string
	}{
		{"the rows cannot be read", func(h *harness) { h.db.matchErr = errors.New("disk gone") }, "could not read the landing bubbles the store holds"},
		{"the finish cannot be read", func(h *harness) { h.db.remediationFinishOfErrs = []error{errors.New("disk gone")} }, "could not read the finish of a landing bubble the store holds live"},
		{"a row does not decode", func(h *harness) {
			for id, row := range h.db.durable["ws-fixer"] {
				row.Row = []byte{0xff}
				h.db.durable["ws-fixer"][id] = row
			}
		}, "a stored landing bubble could not be decoded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			landingWith(t, h, nil)
			drawn := len(landingBubblesOf(h, "ws-fixer"))
			tt.fail(h)

			// Act
			err := h.o.endStaleLandings(context.Background(), nil)

			// Assert
			if err == nil || len(landingBubblesOf(h, "ws-fixer")) != drawn {
				t.Fatalf("endStaleLandings = %v, want an error and nothing drawn", err)
			}
			if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opLiveBubbles, Message: tt.want}); !ok {
				t.Fatalf("records %v, want %q at ERROR", h.logs.Records(), tt.want)
			}
		})
	}
}

func TestABootAndAnAdoptionSettleALandingLeftLive(t *testing.T) {
	tests := []struct {
		name string
		act  func(h *harness) error
	}{
		{"a boot", func(h *harness) error { return h.o.Recover(context.Background(), provenLast(t)) }},
		{"an adoption", func(h *harness) error { return h.o.AdoptWorkspace(context.Background(), "ws-fixer") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			landingWith(t, h, nil)
			forgetFinish(t, h)

			// Act
			err := tt.act(h)

			// Assert
			if err != nil || lastLanding(t, h).GetSettled() == nil {
				t.Fatalf("%s = %v, landing %v; want it settled", tt.name, err, lastLanding(t, h))
			}
		})
	}
}

func TestALeadsFailingGateRecordsItsCasesForTheLeadsReruns(t *testing.T) {
	// Arrange
	h := finishing(t)
	h.runner.runs = []scriptedRun{{Output: failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestA (0.01s)") + "[zettel-tests] daemon: FAILED in 2s\n", Code: 1}}

	// Act
	_ = h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	got := h.db.testCases["ws-fixer"]
	if len(got) != 1 || testcases.Key(got[0]) != testcases.Key(testcases.GoPackage("daemon/internal/merge", []string{"TestA"})) {
		t.Fatalf("recorded %v for the lead, want its gate's failing TestA", got)
	}
}
