package classifier

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"zettel/logging/clock/clocktest"
	"zettel/shared/dlog"
	"zettel/shared/envc"
	"zettel/shared/headless"
	"zettel/shared/prompts"
)

func TestVendorJudgeTakesTheFastPathWithoutAskingTheGuard(t *testing.T) {
	// Arrange: the forbidding guard every test process runs under.
	j := newVendorJudge(forbiddingGuard(t), headless.New(forbiddingGuard(t), "fake-claude", discardSpend, dlog.NewTestLogger()), prompts.Fixed("unused"), dlog.NewTestLogger(), clocktest.NewFake(t, time.Unix(0, 0)))
	j.run = func(context.Context, string) (string, error) {
		t.Fatal("the fast path must not run the vendor")
		return "", nil
	}
	// Act
	got, err := j.Judge(context.Background(), "running", "halt")
	// Assert
	if err != nil {
		t.Fatalf("Judge: %v", err)
	}
	if got.Route != RouteInterrupt || !got.FastPath {
		t.Fatalf("verdict = %+v, want an interrupting fast-path verdict", got)
	}
}

func TestVendorJudgeRefusesWhenVendorCallsAreForbidden(t *testing.T) {
	// Arrange
	j := newVendorJudge(forbiddingGuard(t), headless.New(forbiddingGuard(t), "fake-claude", discardSpend, dlog.NewTestLogger()), prompts.Fixed("unused"), dlog.NewTestLogger(), clocktest.NewFake(t, time.Unix(0, 0)))
	// Act
	_, err := j.Judge(context.Background(), "running", "an ordinary follow-up")
	// Assert
	var forbidden *envc.ForbiddenError
	if !errors.As(err, &forbidden) {
		t.Fatalf("err = %v, want a vendor-guard refusal", err)
	}
	if forbidden.Site != VendorSite {
		t.Fatalf("site = %q, want %q", forbidden.Site, VendorSite)
	}
}

func TestVendorJudgeRoutesEachAnswerToken(t *testing.T) {
	tests := []struct {
		name   string
		answer string
		want   Route
	}{
		{name: "interrupt", answer: TokenInterrupt + "\n", want: RouteInterrupt},
		{name: "after this tool call", answer: TokenAfterToolCall, want: RouteAfterToolCall},
		{name: "hold, padded", answer: " " + TokenHold + " ", want: RouteQueue},
		{name: "reasoning before the token", answer: "Duplicate message; bears on running work, doubt → pass through.\n\n" + TokenAfterToolCall, want: RouteAfterToolCall},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			j, _ := answering(t, permissiveGuard(t), tt.answer, nil)
			// Act
			got, err := j.Judge(context.Background(), "running", "also update the docs")
			// Assert
			if err != nil {
				t.Fatalf("Judge: %v", err)
			}
			if got.Route != tt.want || got.Reason == "" || got.FastPath {
				t.Fatalf("verdict = %+v, want route %s with a stated reason", got, tt.want)
			}
		})
	}
}

func TestVendorJudgeRefusesAnAnswerThatIsNeitherToken(t *testing.T) {
	tests := []struct {
		name   string
		answer string
	}{
		{name: "prose alone", answer: "maybe interject?"},
		{name: "a token followed by prose", answer: TokenHold + "\nbecause it is unrelated"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			j, _ := answering(t, permissiveGuard(t), tt.answer, nil)
			// Act
			_, err := j.Judge(context.Background(), "running", "an ordinary follow-up")
			// Assert: a verdict is never guessed from an unrecognized answer.
			if err == nil {
				t.Fatal("an unrecognized answer must be an error, never a verdict")
			}
		})
	}
}

func TestVendorJudgeSplicesBothPromptsIntoTheQuestion(t *testing.T) {
	// Arrange
	j, asked := answering(t, permissiveGuard(t), TokenHold, nil)
	// Act
	if _, err := j.Judge(context.Background(), "the running turn", "the new message"); err != nil {
		t.Fatalf("Judge: %v", err)
	}
	// Assert
	if !strings.Contains(*asked, "the running turn") || !strings.Contains(*asked, "the new message") {
		t.Fatalf("question = %q, want both prompts spliced in", *asked)
	}
}

func TestVendorJudgeSurfacesAnAbsentBrief(t *testing.T) {
	// Arrange
	j := newVendorJudge(permissiveGuard(t), headless.New(permissiveGuard(t), "fake-claude", discardSpend, dlog.NewTestLogger()), prompts.Fixed("unused"), dlog.NewTestLogger(), clocktest.NewFake(t, time.Unix(0, 0)))
	j.load = func(prompts.Dir, string) (prompts.Prompt, error) { return prompts.Prompt{}, errLoad }
	// Act
	_, err := j.Judge(context.Background(), "running", "an ordinary follow-up")
	// Assert
	if !errors.Is(err, errLoad) {
		t.Fatalf("err = %v, want the loader's failure surfaced", err)
	}
}

func TestVendorJudgeSurfacesARunFailure(t *testing.T) {
	// Arrange
	runErr := errors.New("the vendor exited 1")
	j, _ := answering(t, permissiveGuard(t), "", runErr)
	// Act
	_, err := j.Judge(context.Background(), "running", "an ordinary follow-up")
	// Assert
	if !errors.Is(err, runErr) {
		t.Fatalf("err = %v, want the run's failure surfaced", err)
	}
}

func TestVendorJudgeRefusesWithNoVendorBinaryConfigured(t *testing.T) {
	// Arrange
	j := newVendorJudge(permissiveGuard(t), nil, prompts.Fixed("unused"), dlog.NewTestLogger(), clocktest.NewFake(t, time.Unix(0, 0)))
	// Act
	_, err := j.Judge(context.Background(), "running", "an ordinary follow-up")
	// Assert
	if err == nil {
		t.Fatal("a judge with no vendor binary must refuse, never exec an empty name")
	}
}

// TestSpliceBriefSubstitutesEveryPlaceholder pins the production splicer: the
// brief's own substitution, which is what keeps the question and the answer
// parser from drifting apart.
func TestSpliceBriefSubstitutesEveryPlaceholder(t *testing.T) {
	// Arrange.
	values := map[string]string{
		"token_interrupt":       TokenInterrupt,
		"token_after_tool_call": TokenAfterToolCall,
		"token_hold":            TokenHold,
		"running_turn":          "the running turn",
		"new_message":           "the new message",
	}

	// Act.
	got, err := spliceBrief(routingBrief, values)

	// Assert.
	if err != nil {
		t.Fatalf("spliceBrief() error = %v, want nil", err)
	}
	for _, want := range []string{TokenInterrupt, TokenAfterToolCall, TokenHold, "the running turn", "the new message"} {
		if !strings.Contains(got, want) {
			t.Fatalf("question = %q, want it to contain %q", got, want)
		}
	}
}

// TestSpliceBriefSurfacesAnUnknownPlaceholder pins that the splicer's own
// refusal reaches the judge rather than producing a half-composed question.
func TestSpliceBriefSurfacesAnUnknownPlaceholder(t *testing.T) {
	// Arrange: a value the brief never declared.
	values := map[string]string{"not_a_placeholder": "x"}

	// Act.
	_, err := spliceBrief(routingBrief, values)

	// Assert.
	if err == nil {
		t.Fatal("spliceBrief() = nil error, want the brief's own refusal")
	}
}

func TestVendorJudgeAsksAsPureInference(t *testing.T) {
	// Arrange
	runner := &scriptedPreparer{answer: TokenHold}
	j := newVendorJudge(permissiveGuard(t), runner, prompts.Fixed("unused"), dlog.NewTestLogger(), clocktest.NewFake(t, time.Unix(0, 0)))
	// Act
	_, err := j.run(context.Background(), "q")
	// Assert
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(runner.ran) != 1 || runner.ran[0].Kind != headless.KindInference || len(runner.ran[0].Tools) != 0 {
		t.Fatalf("requests = %+v, want one of pure inference", runner.ran)
	}
}

// TestVendorJudgeSaysWhichProcessItAsked pins the hit rate's one source: a
// verdict, and a failure, name the process that was asked, and one that asked
// none says so.
func TestVendorJudgeSaysWhichProcessItAsked(t *testing.T) {
	failed := errors.New("the vendor exited 1")
	tests := []struct {
		name     string
		incoming string
		// ready is the waiting process, nil when none waits.
		ready *scriptedProcess
		// cold is what a process started for the prompt answers.
		cold    string
		coldErr error
		want    Verdict
		wantErr error
		// wantRan is how many processes were started for the prompt.
		wantRan int
	}{
		{name: "none waits", incoming: "also the docs", cold: TokenHold,
			want: Verdict{Route: RouteQueue, Reason: vendorHoldReason, Process: ProcessCold}, wantRan: 1},
		{name: "none waits and the one started fails", incoming: "also the docs", coldErr: failed,
			want: Verdict{Process: ProcessCold}, wantErr: failed, wantRan: 1},
		{name: "one waits", incoming: "also the docs", ready: &scriptedProcess{answer: TokenInterrupt},
			want: Verdict{Route: RouteInterrupt, Reason: vendorInterruptReason, Process: ProcessReady}},
		{name: "one waits and fails once asked", incoming: "also the docs", ready: &scriptedProcess{err: failed}, cold: TokenHold,
			want: Verdict{Process: ProcessReady}, wantErr: failed},
		{name: "one waits and answers no token", incoming: "also the docs", ready: &scriptedProcess{answer: "perhaps"}, cold: TokenHold,
			want: Verdict{Process: ProcessReady}, wantErr: errAny},
		{name: "one waited and died before the question", incoming: "also the docs", ready: &scriptedProcess{err: headless.ErrEndedUnasked}, cold: TokenAfterToolCall,
			want: Verdict{Route: RouteAfterToolCall, Reason: vendorAfterToolCallReason, Process: ProcessCold}, wantRan: 1},
		{name: "an explicit interrupt asks neither", incoming: "stop", ready: &scriptedProcess{answer: TokenHold},
			want: Verdict{Route: RouteInterrupt, Reason: ExplicitInterruptReason, FastPath: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			runner := &scriptedPreparer{answer: tt.cold, err: tt.coldErr, next: tt.ready}
			j := newVendorJudge(permissiveGuard(t), runner, prompts.Fixed("unused"), dlog.NewTestLogger(), clocktest.NewFake(t, time.Unix(0, 0)))
			j.load = func(prompts.Dir, string) (prompts.Prompt, error) { return routingBrief, nil }
			if tt.ready != nil {
				j.Prepare("ws", "t1")
			}
			// Act
			got, err := j.Judge(context.Background(), "running", tt.incoming)
			// Assert
			if got != tt.want {
				t.Fatalf("verdict = %+v, want %+v", got, tt.want)
			}
			if (err != nil) != (tt.wantErr != nil) || (tt.wantErr != nil && tt.wantErr != errAny && !errors.Is(err, tt.wantErr)) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if len(runner.ran) != tt.wantRan {
				t.Fatalf("%d processes were started for the prompt, want %d", len(runner.ran), tt.wantRan)
			}
		})
	}
}

// errAny stands for a failure whose words are not the subject.
var errAny = errors.New("any")

// TestTheReadyProcessIsAskedTheSameQuestion pins that a prompt's question does
// not depend on which process is asked, and that a waiting process is asked
// once: the next prompt starts its own.
func TestTheReadyProcessIsAskedTheSameQuestion(t *testing.T) {
	// Arrange
	waits := &scriptedProcess{answer: TokenHold}
	runner := &scriptedPreparer{answer: TokenHold, next: waits}
	j := newVendorJudge(permissiveGuard(t), runner, prompts.Fixed("unused"), dlog.NewTestLogger(), clocktest.NewFake(t, time.Unix(0, 0)))
	j.load = func(prompts.Dir, string) (prompts.Prompt, error) { return routingBrief, nil }
	j.Prepare("ws", "t1")

	// Act
	for range 2 {
		if _, err := j.Judge(context.Background(), "running", "also the docs"); err != nil {
			t.Fatalf("Judge: %v", err)
		}
	}

	// Assert
	if len(waits.asked) != 1 || len(runner.ran) != 1 || waits.asked[0] != runner.ran[0].Prompt {
		t.Fatalf("the waiting process was asked %q and the other %+v; want one question each, the same", waits.asked, runner.ran)
	}
	prepared, ran := runner.prepared[0], runner.ran[0]
	ran.Prompt = ""
	if !reflect.DeepEqual(prepared, ran) {
		t.Fatalf("the waiting process was started as %+v, want %+v", prepared, ran)
	}
}
