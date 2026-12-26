package realtest

import (
	"context"
	"fmt"
	"strings"
)

// A REQUESTED ACTIVATION IS NOT FOCUS. The editor says whether it holds the
// desktop's focus, read the way the product reads it:
// `frame-focus-state` over every live frame, which
// `zettel-workspace--emacs-focused-p` (lisp/notifications.el) scans. On macOS
// 14 and later an activation is a request the window server may decline, and a
// declined one looks like a granted one to the key helper.

// FocusState is what the editor said about its own desktop focus.
//
// The zero value is UNREAD on purpose: a press that never asked must not be
// recorded as one that was told Emacs is unfocused, which is the reading that
// condemns the whole show phase.
type FocusState int

const (
	// FocusUnread: nobody asked the editor.
	FocusUnread FocusState = iota
	// FocusFocused: Emacs holds desktop focus, so a real focus edge happened.
	FocusFocused
	// FocusUnfocused: Emacs does not hold desktop focus, so the activation
	// this press asked for was declined.
	FocusUnfocused
	// FocusUnanswered: the editor would not answer, which is never read as
	// either of the two above.
	FocusUnanswered
)

// FocusReading is one answer from the editor about its own focus.
type FocusReading struct {
	State FocusState
	// ProbeFailure names why the editor did not answer, empty when it did.
	ProbeFailure string
}

// emacsFocusForm is the probe, and it MIRRORS THE PRODUCT'S OWN PREDICATE.
//
// `zettel-workspace--emacs-focused-p` scans `frame-focus-state` across every live
// frame rather than the selected one, and the pre-creation hold is built on
// that answer. Asking a different question — the selected frame, the window
// server's idea of frontmost — would let the harness call a focus edge real on
// a reading the product does not consult.
func emacsFocusForm() string {
	return `(if (seq-some #'frame-focus-state (frame-list)) "focused" "unfocused")`
}

// parseFocusReading reads what emacsFocusForm wrote.
//
// An answer that is neither word is UNANSWERED rather than unfocused: a probe
// whose shape changed must not silently start condemning every show phase.
func parseFocusReading(raw string) FocusReading {
	switch strings.TrimSpace(raw) {
	case "focused":
		return FocusReading{State: FocusFocused}
	case "unfocused":
		return FocusReading{State: FocusUnfocused}
	default:
		return FocusReading{
			State:        FocusUnanswered,
			ProbeFailure: fmt.Sprintf("the focus probe answered %q, which is neither focused nor unfocused", raw),
		}
	}
}

// ReadEmacsFocus asks the editor whether it holds desktop focus.
//
// Like ReadInputMark it never answers an error: an editor that would not answer
// has said nothing about focus, and that has to travel WITH the reading so no
// verdict is taken on the strength of it.
func ReadEmacsFocus(ctx context.Context, client *Client) FocusReading {
	raw, err := client.ReadString(ctx, emacsFocusForm())
	if err != nil {
		return FocusReading{
			State:        FocusUnanswered,
			ProbeFailure: fmt.Sprintf("(frame-focus-state) over (frame-list): %v", err),
		}
	}
	return parseFocusReading(raw)
}

// emacsApplicationName is what `System Events` calls the editor, which is what
// FrontmostApp answers with.
const emacsApplicationName = "Emacs"

// focusAfterPressesNote judges where focus ended up after a phase that pressed
// keys, and answers whether that is a finding.
//
// Pure, so the wording of a finding is testable without a window server, and
// this one decides whether a run disturbed the owner's desktop.
//
// A SWEEP THAT ENDS WITH FOCUS SOMEWHERE ELSE IS NOT A FAILURE. The owner may
// click away at any moment, and the policy's answer to that is the next press
// re-taking focus and saying so (refocusNote), not a red run. It is REPORTED so
// a reader of the manifest can see it happened.
func focusAfterPressesNote(what string, sweepHolds bool, before, after string) (string, bool) {
	if !sweepHolds {
		if before != after {
			return fmt.Sprintf("%s left focus on %q, not on %q where it started: with no sweep holding "+
				"focus the driver activates Emacs for each keypress and must restore the prior frontmost "+
				"app, and here it did not", what, after, before), true
		}
		return fmt.Sprintf("%s restored focus to %q after momentarily activating Emacs for each keypress",
			what, after), false
	}
	if after == emacsApplicationName {
		return fmt.Sprintf("%s left Emacs frontmost, which is the sweep's policy: focus was taken once "+
			"before the first realtest and goes back to %q once, from bin/realtest.sh's EXIT trap, however "+
			"the sweep ends", what, before), false
	}
	return fmt.Sprintf("%s ended with %q frontmost rather than Emacs, so something took focus back during "+
		"the run — most likely the owner clicking away. Not a finding against either system: the next press "+
		"re-takes focus and says so, and the sweep still hands focus to %q at its end", what, after, before), false
}
