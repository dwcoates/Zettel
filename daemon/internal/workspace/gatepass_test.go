package workspace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"zettel/daemon/internal/bringup"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/headless"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/prompts"
	"zettel/daemon/internal/shimclient"
	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"
)

// gatedFixture is a fixture whose workspace w1 stands at its cold gate.
func gatedFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	served, _ := coldCompactMenu()
	f.cards.coldGate = &ServedColdGate{VendorSessionID: "vendor-1", Compact: served}
	return f
}

// servedGateOf answers w1's gate once this daemon serves it.
func servedGateOf(t *testing.T, f *fixture) promptqueue.ServedGate {
	t.Helper()
	gate, served, err := f.verbs.AwaitServedGate(context.Background(), "w1")
	if err != nil || !served {
		t.Fatalf("AwaitServedGate = (%v, %v), want the gate served", served, err)
	}
	return gate
}

func TestAwaitServedGateAnswersAGateOnlyOfAnAdoptedWorkspace(t *testing.T) {
	errBound := errors.New("rollout: workspace \"w1\" was not adopted within 48s")
	const waited = "a prompt met the cold gate before this daemon adopted the workspace; the gate's pass waited for the adoption"
	tests := []struct {
		name       string
		ws         ids.WorkspaceID
		first      Standing
		reached    Standing
		awaitErr   error
		wantServed bool
		wantErr    bool
		wantWaited bool
	}{
		{name: "an owned workspace is served with no word of a wait", ws: "w1", first: StandingOwned, reached: StandingOwned, wantServed: true},
		{name: "an unadopted workspace is served once it is adopted", ws: "w1", first: StandingNotYetAdopted, reached: StandingOwned, wantServed: true, wantWaited: true},
		{name: "a workspace handed away is another daemon's", ws: "w1", first: StandingNotYetAdopted, reached: StandingTransferringAway},
		{name: "a wait that outran its bound answers its failure", ws: "w1", first: StandingNotYetAdopted, reached: StandingNotYetAdopted, awaitErr: errBound, wantErr: true},
		{name: "a wait that ends unadopted is a failure", ws: "w1", first: StandingNotYetAdopted, reached: StandingNotYetAdopted, wantErr: true},
		{name: "an unknown workspace is a failure", ws: "nobody", first: StandingOwned, reached: StandingOwned, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := gatedFixture(t)
			f.owner.standing = tt.first
			f.owner.awaitAdopted = func(ids.WorkspaceID) (Standing, error) { return tt.reached, tt.awaitErr }

			// Act
			gate, served, err := f.verbs.AwaitServedGate(context.Background(), tt.ws)

			// Assert
			if served != tt.wantServed || (gate != nil) != tt.wantServed || (err != nil) != tt.wantErr {
				t.Fatalf("AwaitServedGate = (%v, %v, %v), want served %v, failure %v", gate, served, err, tt.wantServed, tt.wantErr)
			}
			if tt.awaitErr != nil && !errors.Is(err, tt.awaitErr) {
				t.Fatalf("AwaitServedGate = %v, want the wait's failure %v", err, tt.awaitErr)
			}
			if _, got := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "info", Operation: opColdGate, Message: waited}); got != tt.wantWaited {
				t.Fatalf("wait recorded = %v, want %v", got, tt.wantWaited)
			}
			if f.cards.coldGatesCleared != 0 {
				t.Fatalf("gates taken = %d, want none taken by the wait", f.cards.coldGatesCleared)
			}
		})
	}
}

func TestAServedGatesPassSaysHowItEnded(t *testing.T) {
	errShim := errors.New("the shim never bound its socket")
	tests := []struct {
		name string
		// arrange runs once the gate is served, before its pass.
		arrange func(f *fixture)
		want    promptqueue.GatePassEnd
		wantErr error
	}{
		{name: "the session came up", arrange: func(*fixture) {}, want: promptqueue.GatePassUp},
		{name: "no gate stands", arrange: func(f *fixture) { f.cards.coldGate = nil }, want: promptqueue.GatePassNone},
		{name: "the workspace was handed away since", arrange: func(f *fixture) { f.owner.standing = StandingTransferringAway }, want: promptqueue.GatePassNone},
		{name: "the workspace was disabled since", arrange: func(f *fixture) {
			record := f.db.workspaces["w1"]
			disabledAt := time.Unix(100, 0)
			record.DisabledAt = &disabledAt
			f.db.workspaces["w1"] = record
		}, want: promptqueue.GatePassNone},
		{name: "the re-open was cut by the daemon's stand-down", arrange: func(f *fixture) {
			ended, cancel := context.WithCancel(context.Background())
			cancel()
			f.fleet.resumeErr, f.fleet.resumeRunCtx = context.Canceled, ended
		}, want: promptqueue.GatePassNone, wantErr: context.Canceled},
		{name: "the re-open failed before its compaction", arrange: func(f *fixture) { f.fleet.resumeErr = errShim },
			want: promptqueue.GatePassNotBegun, wantErr: errShim},
		{name: "the answer was refused before its re-open", arrange: func(f *fixture) { f.queue.gateFateErr = errShim },
			want: promptqueue.GatePassNotBegun, wantErr: errShim},
		{name: "the compaction began and the re-open failed", arrange: func(f *fixture) {
			f.fleet.resumeErr, f.fleet.resumeCompacts = errShim, true
		}, want: promptqueue.GatePassFailed, wantErr: errShim},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := gatedFixture(t)
			gate := servedGateOf(t, f)
			tt.arrange(f)

			// Act
			got := gate.Pass(context.Background())

			// Assert
			if got.End != tt.want || (tt.wantErr != nil && !errors.Is(got.Err, tt.wantErr)) {
				t.Fatalf("Pass = {%s %v}, want {%s %v}", got.End, got.Err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestAServedGateIsPassedByAHaikuCompactionOfTheWholeContext(t *testing.T) {
	// Arrange
	f := gatedFixture(t)

	// Act
	servedGateOf(t, f).Pass(context.Background())

	// Assert
	if len(f.fleet.resumes) != 1 {
		t.Fatalf("re-opens = %d, want 1", len(f.fleet.resumes))
	}
	compact := f.fleet.resumes[0].Remediation.GetCompact()
	if compact.GetModel().GetName() != headless.ModelHaiku || compact.GetScope() != conversationv1.SessionCompactScope_SESSION_COMPACT_SCOPE_ALL {
		t.Fatalf("compact remediation = %v, want Haiku over the whole conversation", compact)
	}
	if !slices.Equal(f.queue.gateFates, []promptqueue.GateFate{promptqueue.GateSend}) {
		t.Fatalf("gate fates = %v, want the held prompts sent", f.queue.gateFates)
	}
}

func TestAPassWhoseDaemonExitsMidCompactionIsCutNotFailed(t *testing.T) {
	// Arrange: the re-open is held until the test ends.
	f := gatedFixture(t)
	f.fleet.resumeHold = make(chan struct{})
	f.fleet.resumeEntered = make(chan struct{})
	f.fleet.resumeSettled = make(chan struct{})
	gate := servedGateOf(t, f)
	life, exit := context.WithCancel(context.Background())
	passed := make(chan promptqueue.GatePass, 1)

	// Act
	go func() { passed <- gate.Pass(life) }()
	<-f.fleet.resumeEntered
	exit()

	// Assert
	if got := <-passed; got.End != promptqueue.GatePassNone || !errors.Is(got.Err, context.Canceled) {
		t.Fatalf("Pass = {%s %v}, want it cut by the exit", got.End, got.Err)
	}
	close(f.fleet.resumeHold)
	<-f.fleet.resumeSettled
}

func TestTellColdGatePassFailedSaysWhetherACompactionBegan(t *testing.T) {
	refused := errors.New("the summarizer refused")
	tests := []struct {
		name string
		end  promptqueue.GatePassEnd
		want string
	}{
		{name: "it began and failed", end: promptqueue.GatePassFailed, want: "gated failed: the summarizer refused"},
		{name: "it never began", end: promptqueue.GatePassNotBegun, want: "gated never began: the summarizer refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			f.workspace("sender", t.TempDir())
			gated := f.workspace("gated", t.TempDir())
			gated.Name = "gated"
			f.db.workspaces[gated.ID] = gated
			for brief, body := range map[string]string{
				BriefColdGatePassFailed:   "{{workspace}} failed: {{why}}",
				BriefColdGatePassNotBegun: "{{workspace}} never began: {{why}}",
			} {
				f.briefs[brief] = prompts.Prompt{Name: brief, Body: body, Placeholders: []string{"workspace", "why"}}
			}

			// Act
			f.verbs.TellColdGatePassFailed(context.Background(), "sender", "gated", promptqueue.GatePass{End: tt.end, Err: refused})

			// Assert
			if told := toldRequester(f, "sender"); !slices.Equal(told, []string{tt.want}) {
				t.Fatalf("notices = %q, want %q", told, tt.want)
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "info", Operation: opColdGate,
				Message: "told the sender its prompt's pass of the cold gate failed"}); !ok {
				t.Fatalf("records = %+v, want the notice recorded", f.log.logger.Records())
			}
		})
	}
}

func TestTellColdGatePassFailedWithNoBriefTellsNobody(t *testing.T) {
	// Arrange: the brief is not shipped.
	f := newFixture(t)
	f.workspace("sender", t.TempDir())
	f.workspace("gated", t.TempDir())

	// Act
	f.verbs.TellColdGatePassFailed(context.Background(), "sender", "gated",
		promptqueue.GatePass{End: promptqueue.GatePassFailed, Err: errors.New("the summarizer refused")})

	// Assert
	if told := toldRequester(f, "sender"); len(told) != 0 {
		t.Fatalf("notices = %q, want none", told)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "error", Operation: opColdGate,
		Message: "could not read a daemon brief"}); !ok {
		t.Fatalf("records = %+v, want the unreadable brief at ERROR", f.log.logger.Records())
	}
}

func TestAReOpenSaysWhetherItsCompactionBegan(t *testing.T) {
	compact := &conversationv1.SessionColdRemediation{Remediation: &conversationv1.SessionColdRemediation_Compact{Compact: wantSummarizer}}
	tests := []struct {
		name    string
		remedy  *conversationv1.SessionColdRemediation
		arrange func(f *fleetFixture)
		want    bool
		wantErr bool
	}{
		{name: "a compaction that ran", remedy: compact, want: true},
		{name: "a summarizer that failed", remedy: compact, want: true, wantErr: true, arrange: func(f *fleetFixture) {
			f.client.summarizeResponse = summarizerRefusal(rejectedVendorStart(), "the summarizer refused")
		}},
		{name: "a conversation with no transcript to compact", remedy: compact, wantErr: true, arrange: func(f *fleetFixture) {
			f.client.summarizeResponse = &shimv1.SummarizeConversationResponse{Result: &shimv1.SummarizeConversationResponse_Failure{
				Failure: &shimv1.SummarizeConversationFailure{
					Cause:  &shimv1.SummarizeConversationFailure_UnknownSession{UnknownSession: &shimv1.StartSessionUnknownSession{}},
					Detail: "no transcript"}}}
		}},
		{name: "a call that broke with no phase relayed", remedy: compact, wantErr: true, arrange: func(f *fleetFixture) {
			f.client.summarizeErr = errors.New("unavailable: unexpected EOF")
		}},
		{name: "a re-open whose shim relayed a compaction's phase", remedy: payRemediation(), want: true, arrange: func(f *fleetFixture) {
			f.client.sessionFrames = []*shimv1.WatchSessionResponse{
				compactionFrame(conversationv1.SessionCompactionPhase_SESSION_COMPACTION_PHASE_SUMMARIZING, 90_000, 0)}
		}},
		{name: "a paid read", remedy: payRemediation()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFleetFixture(t)
			ws := f.workspace("w1")
			parkedGate(t, f, ws)
			if tt.arrange != nil {
				tt.arrange(f)
			}
			var began atomic.Bool

			// Act
			err := f.fleet.ResumeCold(context.Background(), ws.ID, ColdResume{VendorSessionID: "vendor-1", Remediation: tt.remedy, CompactionBegan: &began})

			// Assert
			if (err != nil) != tt.wantErr || began.Load() != tt.want {
				t.Fatalf("ResumeCold = %v, compaction began %v; want failure %v, began %v", err, began.Load(), tt.wantErr, tt.want)
			}
		})
	}
}

func TestAReOpenRefusedAsAStandDownIsCutNotFailed(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		wantSettled []string
	}{
		{name: "another daemon serves the workspace", err: bringup.ErrServedElsewhere, wantSettled: []string{"vendor-1"}},
		{name: "the workspace was disabled", err: bringup.ErrWorkspaceDisabled, wantSettled: []string{"vendor-1"}},
		{name: "this daemon's supervisor stands down, so no gate stands again on it", err: shimclient.ErrStandingDown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := gatedFixture(t)
			gate := servedGateOf(t, f)
			f.fleet.resumeErr = fmt.Errorf("start session: %w", tt.err)

			// Act
			got := gate.Pass(context.Background())

			// Assert
			if got.End != promptqueue.GatePassNone || !errors.Is(got.Err, tt.err) {
				t.Fatalf("Pass = {%s %v}, want it cut by %v", got.End, got.Err, tt.err)
			}
			if len(f.health.opened) != 0 || len(f.cards.reraised) != 0 || !slices.Equal(f.cards.settledTaken, tt.wantSettled) {
				t.Fatalf("faults = %v, gates raised again as failed = %v, gates settled = %v; want none, none, %v",
					f.health.opened, f.cards.reraised, f.cards.settledTaken, tt.wantSettled)
			}
		})
	}
}

func TestPhaseSinkOpensAWatchOnlyForSomebodyWhoAsks(t *testing.T) {
	tests := []struct {
		name                string
		began, onPhase      bool
		wantSink, wantBegan bool
		wantRelayed         int
	}{
		{name: "nobody asks"},
		{name: "the footer asks for the phases", onPhase: true, wantSink: true, wantRelayed: 1},
		{name: "the pass asks whether it began", began: true, wantSink: true, wantBegan: true},
		{name: "both ask", began: true, onPhase: true, wantSink: true, wantBegan: true, wantRelayed: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var began atomic.Bool
			relayed := 0
			var resume ColdResume
			if tt.began {
				resume.CompactionBegan = &began
			}
			if tt.onPhase {
				resume.OnPhase = func(*conversationv1.SessionCompactionProgress) { relayed++ }
			}

			// Act
			sink := resume.phaseSink()
			if sink != nil {
				sink(&conversationv1.SessionCompactionProgress{})
			}

			// Assert
			if (sink != nil) != tt.wantSink || began.Load() != tt.wantBegan || relayed != tt.wantRelayed {
				t.Fatalf("sink %v, began %v, relayed %d; want %v, %v, %d", sink != nil, began.Load(), relayed, tt.wantSink, tt.wantBegan, tt.wantRelayed)
			}
		})
	}
}
