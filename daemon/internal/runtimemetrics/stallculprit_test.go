package runtimemetrics

import (
	"errors"
	"math"
	"testing"

	zettelv1 "zettel/proto/zettel/v1"

	"google.golang.org/protobuf/proto"
)

func named(symbol string) *zettelv1.EditorStallFunction {
	return &zettelv1.EditorStallFunction{Function: &zettelv1.EditorStallFunction_Named{Named: &zettelv1.EditorStallFunctionNamed{Symbol: symbol}}}
}

func anonymous() *zettelv1.EditorStallFunction {
	return &zettelv1.EditorStallFunction{Function: &zettelv1.EditorStallFunction_Anonymous{Anonymous: &zettelv1.EditorStallFunctionAnonymous{}}}
}

func stallOf(c *zettelv1.EditorStallCulprit) *zettelv1.ReportedEditorStall {
	return &zettelv1.ReportedEditorStall{Seconds: 0.2, Culprit: c}
}

func TestValidateEditorStall(t *testing.T) {
	timer := func(f *zettelv1.EditorStallFunction) *zettelv1.EditorStallCulprit {
		return &zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_Timer{Timer: &zettelv1.EditorStallTimer{Function: f}}}
	}
	hooks := func(f *zettelv1.EditorStallFunction) *zettelv1.EditorStallCulprit {
		return &zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_CommandHooks{CommandHooks: &zettelv1.EditorStallCommandHooks{Command: f}}}
	}
	tests := []struct {
		name  string
		stall *zettelv1.ReportedEditorStall
		want  StallCulprit
	}{
		{name: "a Zettel timer is labeled by its name", stall: stallOf(timer(named("zettel-workspace-roster--reconcile"))), want: StallCulprit{Source: "timer", Function: "zettel-workspace-roster--reconcile"}},
		{name: "a foreign timer is labeled other", stall: stallOf(timer(named("doom-modeline-update"))), want: StallCulprit{Source: "timer", Function: "other"}},
		{name: "a closure timer is labeled anonymous", stall: stallOf(timer(anonymous())), want: StallCulprit{Source: "timer", Function: "anonymous"}},
		{name: "a command", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_Command{Command: &zettelv1.EditorStallCommand{Function: named("zettel-workspace-switch")}}}), want: StallCulprit{Source: "command", Function: "zettel-workspace-switch"}},
		{name: "a filter is labeled by its rpc method", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_ProcessFilter{ProcessFilter: &zettelv1.EditorStallProcessFilter{RpcMethod: "WatchHostWorkspace"}}}), want: StallCulprit{Source: "process_filter", Function: "WatchHostWorkspace"}},
		{name: "a sentinel is labeled by its rpc method", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_ProcessSentinel{ProcessSentinel: &zettelv1.EditorStallProcessSentinel{RpcMethod: "ReportLatencies"}}}), want: StallCulprit{Source: "process_sentinel", Function: "ReportLatencies"}},
		{name: "garbage collection", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_GarbageCollection{GarbageCollection: &zettelv1.EditorStallGarbageCollection{}}}), want: StallCulprit{Source: "garbage_collection"}},
		{name: "unattributed", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_Unattributed{Unattributed: &zettelv1.EditorStallUnattributed{}}}), want: StallCulprit{Source: "unattributed"}},
		{name: "a redisplay", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_Redisplay{Redisplay: &zettelv1.EditorStallRedisplay{}}}), want: StallCulprit{Source: "redisplay"}},
		{name: "a foreign process's output", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_ProcessOutput{ProcessOutput: &zettelv1.EditorStallProcessOutput{}}}), want: StallCulprit{Source: "process_output"}},
		{name: "native work", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_Native{Native: &zettelv1.EditorStallNative{}}}), want: StallCulprit{Source: "native"}},
		{name: "a blocked editor", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_Blocked{Blocked: &zettelv1.EditorStallBlocked{}}}), want: StallCulprit{Source: "blocked"}},
		{name: "the input probe", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_InputProbe{InputProbe: &zettelv1.EditorStallInputProbe{}}}), want: StallCulprit{Source: "input_probe"}},
		{name: "the stall's log record", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_StallRecord{StallRecord: &zettelv1.EditorStallRecord{}}}), want: StallCulprit{Source: "stall_record"}},
		{name: "the stall's report", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_StallReport{StallReport: &zettelv1.EditorStallReport{}}}), want: StallCulprit{Source: "stall_report"}},
		{name: "the elisp reload", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_ElispReload{ElispReload: &zettelv1.EditorStallElispReload{}}}), want: StallCulprit{Source: "elisp_reload"}},
		{name: "a Zettel command's hooks are labeled by the command", stall: stallOf(hooks(named("zettel-workspace-switch"))), want: StallCulprit{Source: "command_hooks", Function: "zettel-workspace-switch"}},
		{name: "a foreign command's hooks are labeled other", stall: stallOf(hooks(named("self-insert-command"))), want: StallCulprit{Source: "command_hooks", Function: "other"}},
		{name: "a stall that says when it ended", stall: &zettelv1.ReportedEditorStall{Seconds: 0.2, Culprit: timer(anonymous()), EndedAtMs: proto.Int64(1)}, want: StallCulprit{Source: "timer", Function: "anonymous"}},
		{name: "a set but unassigned culprit is unknown", stall: stallOf(&zettelv1.EditorStallCulprit{}), want: StallCulprit{Source: "unknown"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			kind, culprit, err := ValidateEditorStall(tt.stall)

			// Assert
			if err != nil || kind.Name != "editor_stall" || culprit != tt.want {
				t.Fatalf("ValidateEditorStall = (%v, %+v, %v), want (editor_stall, %+v)", kind.Name, culprit, err, tt.want)
			}
		})
	}
}

func TestValidateEditorStallRefusesAMalformedStall(t *testing.T) {
	timer := func(f *zettelv1.EditorStallFunction) *zettelv1.EditorStallCulprit {
		return &zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_Timer{Timer: &zettelv1.EditorStallTimer{Function: f}}}
	}
	tests := []struct {
		name  string
		stall *zettelv1.ReportedEditorStall
	}{
		{name: "no culprit", stall: &zettelv1.ReportedEditorStall{Seconds: 0.2}},
		{name: "a negative duration", stall: &zettelv1.ReportedEditorStall{Seconds: -1, Culprit: timer(anonymous())}},
		{name: "a NaN duration", stall: &zettelv1.ReportedEditorStall{Seconds: math.NaN(), Culprit: timer(anonymous())}},
		{name: "an empty symbol", stall: stallOf(timer(named("")))},
		{name: "a command's hooks without the command", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_CommandHooks{CommandHooks: &zettelv1.EditorStallCommandHooks{}}})},
		{name: "an end at the epoch", stall: &zettelv1.ReportedEditorStall{Seconds: 0.2, Culprit: timer(anonymous()), EndedAtMs: proto.Int64(0)}},
		{name: "an end before the epoch", stall: &zettelv1.ReportedEditorStall{Seconds: 0.2, Culprit: timer(anonymous()), EndedAtMs: proto.Int64(-5)}},
		{name: "a function neither named nor anonymous", stall: stallOf(timer(&zettelv1.EditorStallFunction{}))},
		{name: "a filter of no Zettel method", stall: stallOf(&zettelv1.EditorStallCulprit{Work: &zettelv1.EditorStallCulprit_ProcessFilter{ProcessFilter: &zettelv1.EditorStallProcessFilter{RpcMethod: "NoSuchMethod"}}})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, _, err := ValidateEditorStall(tt.stall)

			// Assert
			if !errors.Is(err, ErrInvalidLatency) {
				t.Fatalf("err = %v, want ErrInvalidLatency", err)
			}
		})
	}
}

// TestEveryWorkArmHasItsOwnSource fails when the contract gains a kind of
// work the metric does not name.
func TestEveryWorkArmHasItsOwnSource(t *testing.T) {
	// Arrange
	arms := (&zettelv1.EditorStallCulprit{}).ProtoReflect().Descriptor().Oneofs().ByName("work").Fields()
	for i := range arms.Len() {
		arm := arms.Get(i)
		t.Run(string(arm.Name()), func(t *testing.T) {
			c := &zettelv1.EditorStallCulprit{}
			c.ProtoReflect().Mutable(arm)

			// Act: an arm with a function or method is refused without one, but
			// under its own source either way.
			got, _ := stallCulprit(c)

			// Assert
			if got.Source != string(arm.Name()) {
				t.Fatalf("source = %q, want %q", got.Source, arm.Name())
			}
		})
	}
}

func TestAnEditorStallIsServedAsALatencyAndByCulprit(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)
	kind := EditorKinds[zettelv1.EditorLatencyKind_EDITOR_LATENCY_KIND_STALL]
	culprit := StallCulprit{Source: StallSourceProcessFilter, Function: "WatchHostWorkspace"}

	// Act
	s.ObserveEditorStall(kind, culprit, 0.15)
	s.ObserveEditorStall(kind, culprit, 0.25)
	body := scrape(t, s)

	// Assert
	mustContain(t, body,
		`zettel_latency_seconds_count{latency="editor_stall",workspace=""} 2`,
		`zettel_editor_stall_culprit_seconds_bucket{function="WatchHostWorkspace",source="process_filter",le="0.2"} 1`,
		`zettel_editor_stall_culprit_seconds_count{function="WatchHostWorkspace",source="process_filter"} 2`,
		`zettel_editor_stall_culprit_seconds_sum{function="WatchHostWorkspace",source="process_filter"} 0.4`,
	)
}

func TestValidSeconds(t *testing.T) {
	tests := []struct {
		name    string
		seconds float64
		want    bool
	}{
		{name: "zero", seconds: 0, want: true},
		{name: "a positive duration", seconds: 0.2, want: true},
		{name: "a negative duration", seconds: -0.001},
		{name: "NaN", seconds: math.NaN()},
		{name: "positive infinity", seconds: math.Inf(1)},
		{name: "negative infinity", seconds: math.Inf(-1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act / Assert
			if got := validSeconds(tt.seconds); got != tt.want {
				t.Fatalf("validSeconds(%v) = %v, want %v", tt.seconds, got, tt.want)
			}
		})
	}
}
