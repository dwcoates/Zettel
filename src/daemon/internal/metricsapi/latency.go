package metricsapi

import (
	"errors"
	"fmt"
	"math"

	zettelv1 "zettel/proto/zettel/v1"
)

// LatencyKind is one live-reported latency: its vocabulary name and its
// histogram buckets. src/proto/vocab/latencies.json is the record both tables
// are tested against.
type LatencyKind struct {
	Name    string
	Buckets []float64
	// Floor is the vocabulary's detection floor in seconds: the shortest one
	// its runtime reports, 0 where it reports every one.
	Floor float64
}

// RecordsAwake reports whether a latency its runtime measured is still one
// once the time the host slept is taken out of it, AWAKE seconds being left:
// what is under the kind's floor, or nothing at all, is none.
func (k LatencyKind) RecordsAwake(awake float64) bool {
	return awake > 0 && awake >= k.Floor
}

var (
	navigationBuckets = []float64{0.016, 0.033, 0.05, 0.1, 0.2, 0.3, 0.5, 1, 2, 5}
	// textBuckets are fine around the 50 ms the first text is allowed from the
	// shim to the page (first_text_drawn's threshold).
	textBuckets     = []float64{0.005, 0.01, 0.02, 0.03, 0.05, 0.075, 0.1, 0.2, 0.5, 1, 2, 5}
	pageBootBuckets = []float64{0.05, 0.1, 0.2, 0.3, 0.5, 1, 2, 5, 10, 30}
	// stallBuckets bound the waits a person sits through: a stalled loop, a
	// blank page, a reload the editor runs nothing else during.
	stallBuckets = []float64{0.05, 0.1, 0.2, 0.3, 0.5, 1, 2, 5, 10, 30}
	// downtimeBuckets bound a viewed workspace's downtime across a daemon
	// change: handover p50 8.4s and workspace_reconnect p99 71s (2026-11-22).
	downtimeBuckets = []float64{0.1, 0.3, 1, 2, 5, 10, 20, 30, 60, 120}
)

// openShownBuckets bound a workspace's open as the editor shows it, finest
// around its one-second threshold. Emacs making a tab and its panels took 0.10s
// to 0.51s over 19 tabs (2026-12-23), and the daemon's workspace_open holds two
// opens in 30 days, one of 2s to 3s and one of 3s to 5s (2026-12-24). Emacs
// measures no open older than the last bucket.
var openShownBuckets = []float64{0.1, 0.25, 0.5, 0.75, 1, 1.5, 2, 3, 5, 8, 13, 30}

// ReportedKinds are the latencies Emacs and the webapp report.
var ReportedKinds = map[zettelv1.ReportedLatencyKind]LatencyKind{
	zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_SWITCH_REPEAT:      {Name: "switch_repeat", Buckets: navigationBuckets},
	zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_SWITCH_FIRST:       {Name: "switch_first", Buckets: navigationBuckets},
	zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_SWITCH_FIRST_SPARE: {Name: "switch_first_spare", Buckets: navigationBuckets},
	zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_PAGE_BOOT:          {Name: "page_boot", Buckets: pageBootBuckets},
	zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_PROMPT_ECHO:        {Name: "prompt_echo", Buckets: navigationBuckets},
	zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_PAGE_STALL:         {Name: "page_stall", Buckets: stallBuckets, Floor: 0.05},
	zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_RELOAD_BLANK:       {Name: "reload_blank", Buckets: stallBuckets},
	zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_SWITCH_SIDEBAR:     {Name: "switch_sidebar", Buckets: navigationBuckets},
	zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_VIEWED_DOWNTIME:    {Name: "viewed_downtime", Buckets: downtimeBuckets},
	zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_HELD_PROMPT_ECHO:   {Name: "held_prompt_echo", Buckets: navigationBuckets},
	zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_FIRST_TEXT_DRAWN:   {Name: "first_text_drawn", Buckets: textBuckets},
}

// EditorKinds are the editor-wide latencies Emacs reports, which name no
// workspace: their series carry an empty `workspace` label.
var EditorKinds = map[zettelv1.EditorLatencyKind]LatencyKind{
	zettelv1.EditorLatencyKind_EDITOR_LATENCY_KIND_STALL:                {Name: "editor_stall", Buckets: stallBuckets, Floor: 0.05},
	zettelv1.EditorLatencyKind_EDITOR_LATENCY_KIND_ELISP_RELOAD:         {Name: "elisp_reload", Buckets: stallBuckets},
	zettelv1.EditorLatencyKind_EDITOR_LATENCY_KIND_INPUT_WAIT:           {Name: "editor_input_wait", Buckets: stallBuckets, Floor: 0.1},
	zettelv1.EditorLatencyKind_EDITOR_LATENCY_KIND_VIEWED_REATTACH:      {Name: "viewed_reattach", Buckets: downtimeBuckets},
	zettelv1.EditorLatencyKind_EDITOR_LATENCY_KIND_WORKSPACE_OPEN_SHOWN: {Name: "workspace_open_shown", Buckets: openShownBuckets},
}

// WorkspaceOpen is the daemon-measured latency from an OpenWorkspace's
// arrival to its success: the workspace registered open, with its worktree
// there. An open starts no session. Which step an open spent its time in is
// WorkspaceStepName.
var WorkspaceOpen = LatencyKind{Name: "workspace_open", Buckets: []float64{0.1, 0.25, 0.5, 1, 2, 3, 5, 8, 13, 30}}

// ErrInvalidLatency is a latency a client should never have sent.
var ErrInvalidLatency = errors.New("invalid latency")

// validSeconds reports whether s is a duration a client may report: finite
// and not negative. THE ONE check of every reported duration.
func validSeconds(s float64) bool {
	return !math.IsNaN(s) && !math.IsInf(s, 0) && s >= 0
}

// validEndedAt checks the instant a KIND measurement says it ended, in Unix
// milliseconds; nil is an editor that does not say.
func validEndedAt(kind LatencyKind, ms *int64) error {
	if ms != nil && *ms <= 0 {
		return fmt.Errorf("%w: %s ended at %d", ErrInvalidLatency, kind.Name, *ms)
	}
	return nil
}

// validateReported checks one client latency, answering its kind.
func validateReported(l *zettelv1.ReportedLatency) (LatencyKind, error) {
	kind, ok := ReportedKinds[l.GetKind()]
	if !ok {
		return LatencyKind{}, fmt.Errorf("%w: kind %v is not a reported latency", ErrInvalidLatency, l.GetKind())
	}
	if s := l.GetSeconds(); !validSeconds(s) {
		return LatencyKind{}, fmt.Errorf("%w: %s took %v seconds", ErrInvalidLatency, kind.Name, s)
	}
	return kind, nil
}

// validateEditor checks one editor-wide latency, answering its kind.
func validateEditor(l *zettelv1.ReportedEditorLatency) (LatencyKind, error) {
	kind, ok := EditorKinds[l.GetKind()]
	if !ok {
		return LatencyKind{}, fmt.Errorf("%w: kind %v is not an editor latency", ErrInvalidLatency, l.GetKind())
	}
	if s := l.GetSeconds(); !validSeconds(s) {
		return LatencyKind{}, fmt.Errorf("%w: %s took %v seconds", ErrInvalidLatency, kind.Name, s)
	}
	if err := validEndedAt(kind, l.EndedAtMs); err != nil {
		return LatencyKind{}, err
	}
	return kind, nil
}
