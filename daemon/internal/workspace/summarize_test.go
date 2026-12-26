package workspace

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/shimclient"
	"zettel/daemon/internal/startslots"
)

// summarizerRefusal is SummarizeConversation refused summarizer_failed with
// LABEL and DETAIL.
func summarizerRefusal(label *shimv1.StartSessionVendorStartFailed, detail string) *shimv1.SummarizeConversationResponse {
	return &shimv1.SummarizeConversationResponse{
		Result: &shimv1.SummarizeConversationResponse_Failure{Failure: &shimv1.SummarizeConversationFailure{
			Cause:  &shimv1.SummarizeConversationFailure_SummarizerFailed{SummarizerFailed: label},
			Detail: detail,
		}},
	}
}

// compactStart is the StartSession of `vendor-1` whose remediation is the
// cold gate's compaction on Haiku, with one rolled-back turn.
func compactStart() *shimv1.StartSessionRequest {
	return &shimv1.StartSessionRequest{
		WorkspaceName: "w1",
		Profile:       &shimv1.SessionProfile{Kind: &shimv1.SessionProfile_Chat{Chat: &shimv1.SessionProfileChat{}}},
		Source: &shimv1.StartSessionRequest_Resume{Resume: &shimv1.StartSessionResume{
			VendorSessionId: "vendor-1",
			ColdRemediation: &conversationv1.SessionColdRemediation{
				Remediation: &conversationv1.SessionColdRemediation_Compact{Compact: wantSummarizer},
			},
			RolledBackTurns: []*conversationv1.TurnId{{Value: "turn-2"}},
		}},
	}
}

// summaryLabel answers the startLabel ERR is, failing the test when it is
// none.
func summaryLabel(t *testing.T, err error) *startLabel {
	t.Helper()
	var label *startLabel
	if !errors.As(err, &label) {
		t.Fatalf("err = %v, want a labeled start failure", err)
	}
	return label
}

func TestSummarizeBeforeStartAsksTheResumesCompaction(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := resumable(f)
	req := compactStart()

	// Act.
	summary, err := f.fleet.summarizeBeforeStart(context.Background(), f.log.logger, ws, f.client, req, nil)

	// Assert.
	if err != nil || summary != "" {
		t.Fatalf("summarizeBeforeStart = (%q, %v), want no carried summary and no error", summary, err)
	}
	want := &shimv1.SummarizeConversationRequest{
		WorkspaceName: "w1",
		Profile:       req.GetProfile(),
		Summarizer:    wantSummarizer,
		Use: &shimv1.SummarizeConversationRequest_Compact{Compact: &shimv1.SummarizeConversationCompact{
			VendorSessionId: "vendor-1",
			RolledBackTurns: []*conversationv1.TurnId{{Value: "turn-2"}},
		}},
	}
	if len(f.client.summaries) != 1 || f.client.summaries[0].GetSummaryId() == "" {
		t.Fatalf("SummarizeConversation requests = %v, want exactly one, naming its summary", f.client.summaries)
	}
	want.SummaryId = f.client.summaries[0].GetSummaryId()
	if !proto.Equal(f.client.summaries[0], want) {
		t.Fatalf("SummarizeConversation requests = %v, want exactly %v", f.client.summaries, want)
	}
}

func TestSummarizeBeforeStartTellsTheFooterWhetherTheStartCompactsBeforeAskingTheShim(t *testing.T) {
	tests := []struct {
		name string
		req  func() *shimv1.StartSessionRequest
		want bool
	}{
		{name: "a start whose resume compacts says so", req: compactStart, want: true},
		{name: "a start that pays for its cold read says it does not", req: func() *shimv1.StartSessionRequest {
			req := compactStart()
			req.GetResume().ColdRemediation = payRemediation()
			return req
		}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			ws := resumable(f)
			askedWhenTold := -1
			f.footer.onStartCompacts = func() { askedWhenTold = len(f.client.summaries) }

			// Act.
			if _, err := f.fleet.summarizeBeforeStart(context.Background(), f.log.logger, ws, f.client, tt.req(), nil); err != nil {
				t.Fatalf("summarizeBeforeStart: %v", err)
			}

			// Assert.
			want := []startCompactsCall{{ws: ws, compacts: tt.want}}
			if len(f.footer.startCompacts) != 1 || f.footer.startCompacts[0] != want[0] {
				t.Fatalf("SetStartCompacts calls = %+v, want %+v", f.footer.startCompacts, want)
			}
			if askedWhenTold != 0 {
				t.Fatalf("the shim had been asked for %d summaries when the footer was told, want none", askedWhenTold)
			}
		})
	}
}

func TestSummarizeBeforeStartAsksNothingOfAStartThatOwesNoSummary(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := resumable(f)
	req := compactStart()
	req.GetResume().ColdRemediation = payRemediation()

	// Act.
	summary, err := f.fleet.summarizeBeforeStart(context.Background(), f.log.logger, ws, f.client, req, &promptstate.OwedStartWork{})

	// Assert.
	if err != nil || summary != "" || len(f.client.summaries) != 0 {
		t.Fatalf("summarizeBeforeStart = (%q, %v) asking %v, want nothing asked", summary, err, f.client.summaries)
	}
}

func TestSummarizeBeforeStartLogsTheRequestedModel(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := resumable(f)

	// Act.
	if _, err := f.fleet.summarizeBeforeStart(context.Background(), f.log.logger, ws, f.client, compactStart(), nil); err != nil {
		t.Fatalf("summarizeBeforeStart: %v", err)
	}

	// Assert.
	record, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "info", Operation: opSummarize,
		Message: "asking the shim for the summary before the start"})
	if !ok || record.Context["requested_model"] != wantSummarizer.GetModel().GetName() || record.Context["use"] != "compact" {
		t.Fatalf("record = %+v (found %v), want the requested model and the use", record, ok)
	}
}

func TestSummarizeBeforeStartRefusesAnEmptyCarriedSummary(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := resumable(f)
	f.client.summarizeResponse = &shimv1.SummarizeConversationResponse{Result: &shimv1.SummarizeConversationResponse_Success{
		Success: &shimv1.SummarizeConversationSuccess{Use: &shimv1.SummarizeConversationSuccess_Carried{Carried: &shimv1.SummarizeConversationCarried{}}},
	}}
	req := compactStart()
	req.GetResume().ColdRemediation = nil

	// Act.
	_, err := f.fleet.summarizeBeforeStart(context.Background(), f.log.logger, ws, f.client, req, &promptstate.OwedStartWork{SummaryOf: "queue-1"})

	// Assert.
	if err == nil {
		t.Fatal("summarizeBeforeStart = nil, want the empty summary refused")
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "error", Operation: opSummarize,
		Message: "the shim answered the carried summary without one; the session was not started"}); !ok {
		t.Fatalf("records = %+v, want the invariant violation at ERROR", f.log.logger.Records())
	}
}

// TestSummarizeLabelsEachFailure pins how every way the summary can fail is
// labeled for the vendor-start run: the shim's own retry verdict, always
// marked as the compaction, and the daemon's defects unlabeled.
func TestSummarizeLabelsEachFailure(t *testing.T) {
	tests := []struct {
		name          string
		response      *shimv1.SummarizeConversationResponse
		callErr       error
		wantLabeled   bool
		wantRetryable bool
		wantNetwork   bool
		// wantLevel is the record's level: the summarizer's own failure is
		// INFO, its outcome the vendor-start run's to record.
		wantLevel   string
		wantMessage string
	}{
		{
			name:          "a summarizer the vendor failed transiently is retryable",
			response:      summarizerRefusal(retryableVendorStart(), "overloaded"),
			wantLabeled:   true,
			wantRetryable: true,
			wantLevel:     "info",
			wantMessage:   "the shim's summarizer did not complete; the start is refused",
		},
		{
			name:          "a summarizer the network failed is retryable on the network",
			response:      summarizerRefusal(offlineVendorStart(), "getaddrinfo ENOTFOUND"),
			wantLabeled:   true,
			wantRetryable: true,
			wantNetwork:   true,
			wantLevel:     "info",
			wantMessage:   "the shim's summarizer did not complete; the start is refused",
		},
		{
			name:        "a summarizer the vendor rejected is not retried",
			response:    summarizerRefusal(rejectedVendorStart(), "prompt is too long"),
			wantLabeled: true,
			wantLevel:   "info",
			wantMessage: "the shim's summarizer did not complete; the start is refused",
		},
		{
			name: "a conversation with no transcript is not retried",
			response: &shimv1.SummarizeConversationResponse{Result: &shimv1.SummarizeConversationResponse_Failure{Failure: &shimv1.SummarizeConversationFailure{
				Cause: &shimv1.SummarizeConversationFailure_UnknownSession{UnknownSession: &shimv1.StartSessionUnknownSession{}}, Detail: "no transcript"}}},
			wantLabeled: true,
			wantMessage: "the conversation to summarize has no transcript; the start is refused",
		},
		{
			name: "a shim that already started is this daemon's defect",
			response: &shimv1.SummarizeConversationResponse{Result: &shimv1.SummarizeConversationResponse_Failure{Failure: &shimv1.SummarizeConversationFailure{
				Cause: &shimv1.SummarizeConversationFailure_AlreadyStarted{AlreadyStarted: &shimv1.StartSessionAlreadyStarted{}}, Detail: "started"}}},
			wantMessage: "the shim refused the summary already_started; this daemon asked a started shim",
		},
		{
			name:        "a refusal naming no cause is the shim's defect",
			response:    &shimv1.SummarizeConversationResponse{Result: &shimv1.SummarizeConversationResponse_Failure{Failure: &shimv1.SummarizeConversationFailure{Detail: "?"}}},
			wantMessage: "the shim's SummarizeConversation refusal sets no cause",
		},
		{
			name:        "an answer setting no result is the shim's defect",
			response:    &shimv1.SummarizeConversationResponse{},
			wantMessage: "the shim's SummarizeConversation answer sets no result",
		},
		{
			name:        "a call that failed in transport",
			callErr:     errFake,
			wantMessage: "the SummarizeConversation call failed",
		},
		{
			name:        "a call the handover's detach cut is the handover's doing",
			callErr:     fmt.Errorf("%w: unavailable: unexpected EOF", shimclient.ErrDetached),
			wantLevel:   "info",
			wantMessage: "the SummarizeConversation call ended in the handover of its shim to a successor",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			ws := resumable(f)
			f.client.summarizeResponse = tt.response
			f.client.summarizeErr = tt.callErr

			// Act.
			_, err := f.fleet.summarizeBeforeStart(context.Background(), f.log.logger, ws, f.client, compactStart(), nil)

			// Assert.
			if err == nil {
				t.Fatal("summarizeBeforeStart = nil, want the failure")
			}
			var label *startLabel
			if errors.As(err, &label) != tt.wantLabeled {
				t.Fatalf("err = %v labeled %v, want labeled %v", err, label != nil, tt.wantLabeled)
			}
			if tt.wantLabeled && (!label.compaction || label.retryable != tt.wantRetryable || label.network != tt.wantNetwork) {
				t.Fatalf("label = %+v, want compaction, retryable %v, network %v", label, tt.wantRetryable, tt.wantNetwork)
			}
			level := tt.wantLevel
			if level == "" {
				level = "error"
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: level, Message: tt.wantMessage}); !ok {
				t.Fatalf("records = %+v, want %q at %s", f.log.logger.Records(), tt.wantMessage, level)
			}
		})
	}
}

// TestSummarizeBoundFires pins the summary's own bound: a summarizer that
// does not answer inside it fails the start loudly as a compaction that is
// not retried, naming the bound and the time it was sized from.
func TestSummarizeBoundFires(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := resumable(f)
	f.fleet.summarizeBound = 10 * time.Millisecond
	f.client.summarizeHold = make(chan struct{})

	// Act.
	_, err := f.fleet.summarizeBeforeStart(context.Background(), f.log.logger, ws, f.client, compactStart(), nil)

	// Assert.
	label := summaryLabel(t, err)
	if !label.compaction || label.retryable || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("label = %+v (err %v), want a compaction failure that is not retried and wraps the deadline", label, err)
	}
	record, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "error", Operation: opSummarize,
		Message: "the shim's summarizer did not answer inside its bound; the start is refused and not retried"})
	if !ok || record.Context["bound_ms"] != int64(10) || record.Context["expected_ms"] != summarizeExpected.Milliseconds() {
		t.Fatalf("record = %+v (found %v), want the bound and the expected time", record, ok)
	}
}

// TestAStartSummarizesBeforeItsStartSession pins the order on a whole
// bring-up: the compaction is asked before the StartSession, and a
// compaction that fails sends no StartSession at all.
func TestAStartSummarizesBeforeItsStartSession(t *testing.T) {
	tests := []struct {
		name       string
		summarize  *shimv1.SummarizeConversationResponse
		wantStarts int
	}{
		{name: "a written compaction is followed by its start", wantStarts: 1},
		{name: "a failed compaction sends no start", summarize: summarizerRefusal(rejectedVendorStart(), "prompt is too long"), wantStarts: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			ws := owing(f, promptstate.OwedStartWork{Compact: true})
			f.client.summarizeResponse = tt.summarize
			f.client.response = startedResponse("vendor-1")
			summariesAtStart := -1
			f.client.onStart = func() { summariesAtStart = len(f.client.summaries) }

			// Act.
			_ = f.fleet.Start(context.Background(), ws)

			// Assert.
			if len(f.client.requests) != tt.wantStarts {
				t.Fatalf("StartSession requests = %d, want %d", len(f.client.requests), tt.wantStarts)
			}
			if tt.wantStarts == 1 && summariesAtStart != 1 {
				t.Fatalf("summaries asked before the start = %d, want the one compaction", summariesAtStart)
			}
		})
	}
}

func TestASummaryItsCallerLeftIsNoFailure(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := resumable(f)
	f.client.summarizeHold = make(chan struct{})
	ctx, leave := context.WithCancel(context.Background())
	leave()

	// Act.
	_, err := f.fleet.summarizeBeforeStart(ctx, f.log.logger, ws, f.client, compactStart(), nil)

	// Assert.
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the caller's cancellation", err)
	}
	if errs := dlog.FilterRecords(f.log.logger.Records(), dlog.RecordQuery{Level: "error"}); len(errs) != 0 {
		t.Fatalf("error records = %+v, want none", errs)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "info", Operation: opBringUp,
		Message: "the start was cut short: its caller went away while it waited"}); !ok {
		t.Fatalf("records = %+v, want the cut summary stated", f.log.logger.Records())
	}
}

// TestAsksForSummaryIsWhenASummaryIsAsked pins the predicate against the
// requests summarizeBeforeStart makes of the shim.
func TestAsksForSummaryIsWhenASummaryIsAsked(t *testing.T) {
	paid := compactStart()
	paid.GetResume().ColdRemediation = payRemediation()
	fresh := compactStart()
	fresh.Source = nil
	tests := []struct {
		name    string
		req     *shimv1.StartSessionRequest
		carried *promptstate.OwedStartWork
		want    bool
	}{
		{name: "a resume that compacts", req: compactStart(), want: true},
		{name: "a resume that pays", req: paid, want: false},
		{name: "a start with no resume", req: fresh, want: false},
		{name: "a carried summary", req: fresh, carried: &promptstate.OwedStartWork{SummaryOf: "queue-1"}, want: true},
		{name: "owed work with no summary", req: fresh, carried: &promptstate.OwedStartWork{}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			ws := resumable(f)

			// Act.
			got := asksForSummary(tt.req, tt.carried)
			if _, err := f.fleet.summarizeBeforeStart(context.Background(), f.log.logger, ws, f.client, tt.req, tt.carried); err != nil {
				t.Fatalf("summarizeBeforeStart: %v", err)
			}

			// Assert.
			if asked := len(f.client.summaries) > 0; got != tt.want || asked != tt.want {
				t.Fatalf("asksForSummary = %v with a summary asked %v, want both %v", got, asked, tt.want)
			}
		})
	}
}

// compactingOnOneSlot is a fixture whose workspace compacts at its next start,
// on a fleet that starts one vendor at a time, with a shim that says its
// summarizer is up and then writes until the hold closes.
func compactingOnOneSlot(t *testing.T) (*fleetFixture, ids.WorkspaceID) {
	t.Helper()
	f := newFleetFixture(t)
	f.fleet.startSlots = startslots.New(1)
	ws := owing(f, promptstate.OwedStartWork{Compact: true})
	f.client.summaryFrames = func(summaryID string) []*shimv1.WatchSessionResponse {
		return []*shimv1.WatchSessionResponse{summarizerRunningFrame(summaryID)}
	}
	f.client.summarizeHold = make(chan struct{})
	f.client.summarizing = make(chan struct{})
	f.client.response = startedResponse("vendor-1")
	return f, ws
}

// takeYieldedSlot waits until the start STARTED reports on is asking for its
// summary, its slot held, then takes that slot for another start: it answers
// only once the summarizing start has yielded it.
func takeYieldedSlot(t *testing.T, f *fleetFixture, started <-chan error) startslots.Release {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), verbWaitBound)
	defer cancel()
	select {
	case <-f.client.summarizing:
	case err := <-started:
		t.Fatalf("the start ended before it asked for its summary: %v", err)
	case <-ctx.Done():
		t.Fatal("the start never asked for its summary")
	}
	release, err := f.fleet.startSlots.Acquire(ctx, "another")
	if err != nil {
		t.Fatalf("the slot was not yielded while the summary was written: %v", err)
	}
	return release
}

// TestAnotherStartTakesTheSlotWhileASummaryIsWritten pins the goal: a start
// never waits for another's summary, and the summarizing start holds a slot
// again before its own session's vendor starts.
func TestAnotherStartTakesTheSlotWhileASummaryIsWritten(t *testing.T) {
	// Arrange.
	f, ws := compactingOnOneSlot(t)
	heldAtStart := false
	f.client.onStart = func() { heldAtStart = f.fleet.startSlots.Holds(ws) }
	started := make(chan error, 1)
	go func() { started <- f.fleet.Start(context.Background(), ws) }()

	// Act: the other start is through before the summary is written.
	takeYieldedSlot(t, f, started)()
	close(f.client.summarizeHold)
	startErr := <-started

	// Assert.
	if startErr != nil {
		t.Fatalf("Start = %v, want it to go through once its summary is written", startErr)
	}
	if !heldAtStart {
		t.Fatal("the session's vendor started without a slot")
	}
	if _, ok := f.fleet.startSlots.TryAcquire("later"); !ok {
		t.Fatal("the one slot is still taken after the start returned")
	}
}

// TestAStartThatEndsDuringItsSummaryLeaksNoSlot pins every way a start ends
// with its slot yielded.
func TestAStartThatEndsDuringItsSummaryLeaksNoSlot(t *testing.T) {
	tests := []struct {
		name string
		end  func(f *fleetFixture, cancel context.CancelFunc)
		// arrange scripts what the summary answers once it is let go.
		arrange func(f *fleetFixture)
	}{
		{
			name: "the summary fails",
			arrange: func(f *fleetFixture) {
				f.client.summarizeResponse = summarizerRefusal(rejectedVendorStart(), "refused")
			},
			end: func(f *fleetFixture, _ context.CancelFunc) { close(f.client.summarizeHold) },
		},
		{
			name:    "its shim dies",
			arrange: func(f *fleetFixture) { f.client.summarizeErr = errors.New("unavailable: unexpected EOF") },
			end:     func(f *fleetFixture, _ context.CancelFunc) { close(f.client.summarizeHold) },
		},
		{
			name:    "its caller goes away",
			arrange: func(*fleetFixture) {},
			end:     func(_ *fleetFixture, cancel context.CancelFunc) { cancel() },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f, ws := compactingOnOneSlot(t)
			tt.arrange(f)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			started := make(chan error, 1)
			go func() { started <- f.fleet.Start(ctx, ws) }()
			release := takeYieldedSlot(t, f, started)

			// Act.
			tt.end(f, cancel)
			startErr := <-started
			release()

			// Assert.
			if startErr == nil {
				t.Fatal("Start = nil, want the start to fail")
			}
			if _, ok := f.fleet.startSlots.TryAcquire("later"); !ok || f.fleet.startSlots.Waiting() != 0 {
				t.Fatalf("the one slot is free = %v with %d in line, want it free and nobody waiting", ok, f.fleet.startSlots.Waiting())
			}
			if _, ok := f.fleet.startSlots.TryAcquire("one too many"); ok {
				t.Fatal("a second slot is free in a pool of one: the ended start gave its slot back twice")
			}
		})
	}
}

// TestASummaryKeepsItsSlotWhenTheShimDoesNotSayItsSummarizerIsUp pins the
// reading of silence: the process may still be starting.
func TestASummaryKeepsItsSlotWhenTheShimDoesNotSayItsSummarizerIsUp(t *testing.T) {
	tests := []struct {
		name     string
		arrange  func(f *fleetFixture)
		wantWarn bool
	}{
		{name: "a shim that says nothing", arrange: func(*fleetFixture) {}},
		{
			name: "a shim that says something else",
			arrange: func(f *fleetFixture) {
				f.client.summaryFrames = func(string) []*shimv1.WatchSessionResponse {
					return []*shimv1.WatchSessionResponse{phaseFrame()}
				}
			},
		},
		{
			name: "a shim that says it of a summary an earlier start left running",
			arrange: func(f *fleetFixture) {
				f.client.summaryFrames = func(string) []*shimv1.WatchSessionResponse {
					return []*shimv1.WatchSessionResponse{summarizerRunningFrame("an-earlier-summary")}
				}
			},
		},
		{
			name:     "a watch that does not open",
			arrange:  func(f *fleetFixture) { f.client.watchSessionErr = errors.New("refused") },
			wantWarn: true,
		},
		{
			name:    "a shim this daemon is standing down",
			arrange: func(f *fleetFixture) { f.client.watchSessionErr = shimclient.ErrStandDownOrdered },
		},
		{
			name:    "a shim handed to a successor",
			arrange: func(f *fleetFixture) { f.client.watchSessionErr = shimclient.ErrDetached },
		},
		{
			name:    "a shim that died",
			arrange: func(f *fleetFixture) { f.client.watchSessionErr = shimclient.ErrShimDied },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			f.fleet.startSlots = startslots.New(1)
			ws := resumable(f)
			f.fleet.startSlots.TryAcquire(ws)
			tt.arrange(f)

			// Act.
			_, err := f.fleet.summarizeBeforeStart(context.Background(), f.log.logger, ws, f.client, compactStart(), nil)

			// Assert.
			if err != nil {
				t.Fatalf("summarizeBeforeStart: %v", err)
			}
			if _, yielded := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "info", Operation: opSummarize,
				Message: "the summarizer's process is up; the start's slot goes to the next in line while the model writes"}); yielded || !f.fleet.startSlots.Holds(ws) {
				t.Fatalf("yielded = %v, holds %v; want the slot kept throughout", yielded, f.fleet.startSlots.Holds(ws))
			}
			if _, warned := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "warn", Operation: opSummarize,
				Message: "the summary holds its start's slot throughout: the watch for the summarizer's process would not open"}); warned != tt.wantWarn {
				t.Fatalf("warned = %v, want %v", warned, tt.wantWarn)
			}
		})
	}
}

// phaseFrame is one compaction phase on the session stream.
func phaseFrame() *shimv1.WatchSessionResponse {
	return &shimv1.WatchSessionResponse{Frame: &shimv1.WatchSessionResponse_Update{Update: &conversationv1.SessionUpdate{
		Update: &conversationv1.SessionUpdate_CompactionProgress{CompactionProgress: &conversationv1.SessionCompactionProgress{}},
	}}}
}

// TestAStartThatDoesNotGetItsSlotBackStops pins the wait after a summary: a
// caller that left is no failure, and a caller's bound that ran out is one.
func TestAStartThatDoesNotGetItsSlotBackStops(t *testing.T) {
	tests := []struct {
		name          string
		ctx           func() (context.Context, context.CancelFunc)
		want          error
		wantOperation string
		wantLevel     string
		wantMessage   string
	}{
		{
			name: "its caller went away",
			ctx: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx, cancel
			},
			want: context.Canceled, wantOperation: opBringUp, wantLevel: "info",
			wantMessage: "the start was cut short: its caller went away while it waited",
		},
		{
			name: "its caller's bound ran out",
			ctx: func() (context.Context, context.CancelFunc) {
				return context.WithDeadline(context.Background(), time.Unix(0, 0))
			},
			want: context.DeadlineExceeded, wantOperation: opSummarize, wantLevel: "error",
			wantMessage: "the start did not get its vendor-start slot back before its caller's bound",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: another start holds the one slot this one yielded.
			f := newFleetFixture(t)
			f.fleet.startSlots = startslots.New(1)
			ws := resumable(f)
			f.fleet.startSlots.TryAcquire(ws)
			f.fleet.startSlots.StepAside(ws)
			f.fleet.startSlots.TryAcquire("another")
			ctx, cancel := tt.ctx()
			defer cancel()

			// Act.
			err := f.fleet.takeSlotBack(ctx, f.log.logger, ws)

			// Assert.
			if !errors.Is(err, tt.want) {
				t.Fatalf("takeSlotBack = %v, want %v", err, tt.want)
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: tt.wantLevel, Operation: tt.wantOperation, Message: tt.wantMessage}); !ok {
				t.Fatalf("records = %+v, want %q at %s", f.log.logger.Records(), tt.wantMessage, tt.wantLevel)
			}
		})
	}
}
