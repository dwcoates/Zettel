package runtimemetrics

import (
	"fmt"
	"strings"

	zettelv1 "zettel/proto/zettel/v1"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// EditorStallCulpritName is the histogram of the editor's command-loop
// stalls by the work that held the loop longest across each: its count and
// sum are the stalls each culprit caused and how long they lasted.
const EditorStallCulpritName = "zettel_editor_stall_culprit_seconds"

// The `source' label's closed vocabulary: the arm of
// zettel.v1.EditorStallCulprit.work, and `unknown' for an arm this
// daemon's schema does not name.
const (
	StallSourceTimer             = "timer"
	StallSourceProcessFilter     = "process_filter"
	StallSourceProcessSentinel   = "process_sentinel"
	StallSourceCommand           = "command"
	StallSourceGarbageCollection = "garbage_collection"
	StallSourceUnattributed      = "unattributed"
	StallSourceRedisplay         = "redisplay"
	StallSourceProcessOutput     = "process_output"
	StallSourceCommandHooks      = "command_hooks"
	StallSourceNative            = "native"
	StallSourceBlocked           = "blocked"
	StallSourceInputProbe        = "input_probe"
	StallSourceStallRecord       = "stall_record"
	StallSourceStallReport       = "stall_report"
	StallSourceElispReload       = "elisp_reload"
	StallSourceUnknown           = "unknown"
)

// The `function' label of a function that is not zettel's own, and of
// one with no name.
const (
	StallFunctionOther     = "other"
	StallFunctionAnonymous = "anonymous"
)

// stallOwnPrefix begins the name of every function of Zettel's own; the
// label names those, and folds every other into StallFunctionOther, so the
// label is a set this codebase's own definitions bound.
const stallOwnPrefix = "zettel"

// StallCulprit is one stall's culprit as its metric labels it, the editor's
// and a page's alike.
type StallCulprit struct {
	// Source is the kind of work, from the reporting runtime's closed
	// vocabulary: the editor's above, a page's in pagestallculprit.go.
	Source string
	// Function is the function or rpc method, or "" for a source that has
	// none (garbage collection, redisplay, native, blocked and the rest whose
	// arm carries no function).
	Function string
}

// zettelMethods are the Zettel service's methods: the closed set a
// process culprit's rpc_method is drawn from.
var zettelMethods = zettelv1.File_zettel_v1_service_proto.Services().ByName("Zettel").Methods()

// ValidateEditorStall checks one stall Emacs reported, answering the
// `editor_stall' latency it records and its culprit's labels. Every error
// wraps ErrInvalidLatency.
func ValidateEditorStall(s *zettelv1.ReportedEditorStall) (LatencyKind, StallCulprit, error) {
	kind := EditorKinds[zettelv1.EditorLatencyKind_EDITOR_LATENCY_KIND_STALL]
	if sec := s.GetSeconds(); !validSeconds(sec) {
		return LatencyKind{}, StallCulprit{}, fmt.Errorf("%w: %s took %v seconds", ErrInvalidLatency, kind.Name, sec)
	}
	c := s.GetCulprit()
	if c == nil {
		return LatencyKind{}, StallCulprit{}, fmt.Errorf("%w: a stall names no culprit", ErrInvalidLatency)
	}
	culprit, err := stallCulprit(c)
	if err != nil {
		return LatencyKind{}, StallCulprit{}, err
	}
	if err := validEndedAt(kind, s.EndedAtMs); err != nil {
		return LatencyKind{}, StallCulprit{}, err
	}
	return kind, culprit, nil
}

// stallCulprit answers C's labels.
func stallCulprit(c *zettelv1.EditorStallCulprit) (StallCulprit, error) {
	switch w := c.GetWork().(type) {
	case *zettelv1.EditorStallCulprit_Timer:
		fn, err := stallFunction(w.Timer.GetFunction())
		return StallCulprit{Source: StallSourceTimer, Function: fn}, err
	case *zettelv1.EditorStallCulprit_Command:
		fn, err := stallFunction(w.Command.GetFunction())
		return StallCulprit{Source: StallSourceCommand, Function: fn}, err
	case *zettelv1.EditorStallCulprit_ProcessFilter:
		m, err := stallMethod(w.ProcessFilter.GetRpcMethod())
		return StallCulprit{Source: StallSourceProcessFilter, Function: m}, err
	case *zettelv1.EditorStallCulprit_ProcessSentinel:
		m, err := stallMethod(w.ProcessSentinel.GetRpcMethod())
		return StallCulprit{Source: StallSourceProcessSentinel, Function: m}, err
	case *zettelv1.EditorStallCulprit_GarbageCollection:
		return StallCulprit{Source: StallSourceGarbageCollection}, nil
	case *zettelv1.EditorStallCulprit_Unattributed:
		return StallCulprit{Source: StallSourceUnattributed}, nil
	case *zettelv1.EditorStallCulprit_Redisplay:
		return StallCulprit{Source: StallSourceRedisplay}, nil
	case *zettelv1.EditorStallCulprit_ProcessOutput:
		return StallCulprit{Source: StallSourceProcessOutput}, nil
	case *zettelv1.EditorStallCulprit_CommandHooks:
		fn, err := stallFunction(w.CommandHooks.GetCommand())
		return StallCulprit{Source: StallSourceCommandHooks, Function: fn}, err
	case *zettelv1.EditorStallCulprit_Native:
		return StallCulprit{Source: StallSourceNative}, nil
	case *zettelv1.EditorStallCulprit_Blocked:
		return StallCulprit{Source: StallSourceBlocked}, nil
	case *zettelv1.EditorStallCulprit_InputProbe:
		return StallCulprit{Source: StallSourceInputProbe}, nil
	case *zettelv1.EditorStallCulprit_StallRecord:
		return StallCulprit{Source: StallSourceStallRecord}, nil
	case *zettelv1.EditorStallCulprit_StallReport:
		return StallCulprit{Source: StallSourceStallReport}, nil
	case *zettelv1.EditorStallCulprit_ElispReload:
		return StallCulprit{Source: StallSourceElispReload}, nil
	default:
		// Set but unassigned: a kind of work this schema revision does not name.
		return StallCulprit{Source: StallSourceUnknown}, nil
	}
}

// stallFunction answers the label of a timer's or a command's function.
func stallFunction(f *zettelv1.EditorStallFunction) (string, error) {
	switch fn := f.GetFunction().(type) {
	case *zettelv1.EditorStallFunction_Named:
		sym := fn.Named.GetSymbol()
		if sym == "" {
			return "", fmt.Errorf("%w: a stall's function is named by an empty symbol", ErrInvalidLatency)
		}
		if strings.HasPrefix(sym, stallOwnPrefix) {
			return sym, nil
		}
		return StallFunctionOther, nil
	case *zettelv1.EditorStallFunction_Anonymous:
		return StallFunctionAnonymous, nil
	default:
		return "", fmt.Errorf("%w: a stall's function says neither its name nor that it has none", ErrInvalidLatency)
	}
}

// stallMethod answers M when it names a method of service Zettel.
func stallMethod(m string) (string, error) {
	if zettelMethods.ByName(protoreflect.Name(m)) == nil {
		return "", fmt.Errorf("%w: %q is not a method of service Zettel", ErrInvalidLatency, m)
	}
	return m, nil
}

// ObserveEditorStall records one stall, already validated: as the
// `editor_stall' latency under the empty workspace, and by its culprit. The
// off surface records nothing.
func (s *Surface) ObserveEditorStall(kind LatencyKind, culprit StallCulprit, seconds float64) {
	if s == nil {
		return
	}
	s.latencies.observe("", kind, seconds)
	s.latencies.observeCulprit(culprit, kind.Buckets, seconds)
}
