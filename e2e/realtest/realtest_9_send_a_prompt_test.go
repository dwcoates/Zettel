//go:build realtest

package realtest

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
	"unicode/utf8"
)

// REALTEST 9: SEND A PROMPT.
//
// What only real keys show: a prompt typed into the composer and sent with RET
// is delivered, opens a turn, and is answered and drawn. The vendor is the
// shim's fake: the act refuses, before the launch and again before the first
// key, unless every process that could call the real one carries the guard.
//
// It types into the one workspace ZETTEL_REALTEST_PROMPT_WORKSPACE names, which
// the owner has selected, and creates, finishes, renames and kills nothing.

const (
	promptWorkspaceEnv = "ZETTEL_REALTEST_PROMPT_WORKSPACE"
	prompt             = "realtest nine sends this prompt"

	// openedCeiling bounds the send to the turn opening, a cold session start
	// included: p99 25s over 182 turns in the workspace logs, 2026-12-20..26.
	// 2.4x.
	openedCeiling = 60 * time.Second
	// deliveredCeiling bounds the opened turn to the daemon's delivery record,
	// which follows it: max 4.8s over 3471 deliveries, same logs. 2.5x.
	deliveredCeiling = 12 * time.Second
	// drawnCeiling bounds the delivery to the drawn answer. NOT MEASURED: no
	// log held a turn answered by the fake vendor on 2026-12-26.
	drawnCeiling = 30 * time.Second
)

// promptTarget is the one workspace the run may type into.
func (r *run) promptTarget(t *testing.T) Workspace {
	t.Helper()
	name := os.Getenv(promptWorkspaceEnv)
	if name == "" {
		t.Fatalf("refusing: set %s to the name of the open workspace this act may send a prompt in", promptWorkspaceEnv)
	}
	var found []Workspace
	for _, ws := range r.open {
		if ws.Name == name {
			found = append(found, ws)
		}
	}
	if len(found) != 1 {
		t.Fatalf("refusing: %d open workspaces are called %q, and the act types into exactly one", len(found), name)
	}
	return found[0]
}

// composer is the state of the selected workspace and its composer.
type composer struct {
	Selected   string `json:"selected"`
	Name       string `json:"name"`
	Tab        string `json:"tab"`
	Text       string `json:"text"`
	Focused    bool   `json:"focused"`
	Evil       string `json:"evil"`
	Minibuffer int    `json:"minibuffer"`
}

func (r *run) composer(ctx context.Context, t *testing.T) composer {
	t.Helper()
	var state composer
	r.read(ctx, t, &state, fmt.Sprintf(`(let* ((name (%s))
       (buffer (and name (%s name))))
  (list (cons 'selected (or (%s) ""))
        (cons 'name (or name ""))
        (cons 'tab (format "%%s" (and name (%s name))))
        (cons 'text (or (and name (%s name)) ""))
        (cons 'focused (if (and buffer (eq (window-buffer (frame-selected-window)) buffer)) t :json-false))
        (cons 'evil (format "%%s" (and buffer (buffer-local-value 'evil-state buffer))))
        (cons 'minibuffer (minibuffer-depth))))`,
		reliedFunction("current-name"), reliedFunction("input-buffer"), reliedFunction("selected-id"),
		reliedFunction("tab-state"), reliedFunction("read-input")))
	return state
}

// awaitComposer waits until the composer satisfies want, and answers it.
func (r *run) awaitComposer(ctx context.Context, t *testing.T, what string, want func(composer) bool) composer {
	t.Helper()
	var state composer
	if !await(ctx, switchCeiling, func() bool {
		state = r.composer(ctx, t)
		return want(state)
	}) {
		t.Fatalf("%s did not happen within %s; the composer reads %+v", what, switchCeiling, state)
	}
	return state
}

// awaitRecord waits for the record id names that match accepts.
func (r *run) awaitRecord(ctx context.Context, t *testing.T, id string, bound time.Duration,
	match func(record) bool) {
	t.Helper()
	sent := time.Now()
	if !await(ctx, bound, func() bool {
		_, ok := firstRecord(r.records(t), reliedRecord(id), match)
		return ok
	}) {
		t.Fatalf("no record %q of the prompt was written within %s", reliedRecord(id), bound)
	}
	r.note(t, "%s seen %s after the wait for it began", id, time.Since(sent).Round(time.Millisecond))
}

func TestRealtestSendAPrompt(t *testing.T) {
	ctx := context.Background()
	r := beginRun(ctx, t, "realtest-9", "Realtest 9 — send a prompt")
	target := r.promptTarget(t)
	chords, err := typingChords(prompt)
	if err != nil {
		t.Fatalf("spell the prompt: %v", err)
	}

	// BEFORE ANYTHING IS LAUNCHED: a daemon or shim already running keeps the
	// environment it started with.
	r.refuseUnguarded(ctx, t)
	if !r.client.Alive(ctx) {
		r.coldStart(ctx, t)
		r.awaitStartup(ctx, t)
	}

	// EVERY REFUSAL COMES BEFORE THE FIRST KEY.
	r.refuseUnguarded(ctx, t)
	state := r.composer(ctx, t)
	if state.Minibuffer != 0 {
		t.Fatalf("refusing: a minibuffer is up, so a key pressed now would answer its question")
	}
	if state.Selected != target.ID {
		t.Fatalf("refusing: %q is not the selected workspace; select it and run again", target.Name)
	}
	switch state.Tab {
	case ":idle", ":ready", ":done":
	default:
		t.Fatalf("refusing: %q is in the state %s, and a prompt goes only into a workspace at rest", target.Name, state.Tab)
	}
	if state.Text != "" {
		t.Fatalf("refusing: the composer of %q holds a draft, which the typed prompt would be added to", target.Name)
	}

	before := r.frontmost(ctx, t)
	driver := r.keyDriver(ctx, t)
	if !state.Focused {
		r.press(ctx, t, driver, escapeChord)
		r.press(ctx, t, driver, reliedChords("leader")...)
		r.press(ctx, t, driver, reliedChords("focus-input")...)
		r.awaitComposer(ctx, t, "the composer taking the focus", func(c composer) bool { return c.Focused })
	}
	r.press(ctx, t, driver, insertChord)
	r.awaitComposer(ctx, t, "insert state in the composer", func(c composer) bool {
		return c.Focused && c.Evil == "insert"
	})
	r.press(ctx, t, driver, chords...)
	// THE SEND KEY IS PRESSED ONLY ON THE PROMPT ITSELF: a dropped or added
	// character is not sent.
	r.awaitComposer(ctx, t, "the composer holding exactly the prompt", func(c composer) bool {
		return c.Focused && c.Text == prompt
	})
	r.press(ctx, t, driver, escapeChord)
	r.press(ctx, t, driver, reliedChords("send")...)

	ofTarget := func(rec record) bool { return rec.WorkspaceID == target.ID }
	r.awaitRecord(ctx, t, "input-send", switchCeiling, func(rec record) bool { return rec.field("ws") == state.Name })
	r.awaitRecord(ctx, t, "turn-opened", openedCeiling, ofTarget)
	r.awaitRecord(ctx, t, "prompt-delivered", deliveredCeiling, ofTarget)
	answer := utf8.RuneCountInString(reliedValue("fake-answer"))
	r.awaitRecord(ctx, t, "response-settled", drawnCeiling, func(rec record) bool {
		var characters int
		_, err := fmt.Sscan(rec.field("characters"), &characters)
		return ofTarget(rec) && err == nil && characters >= answer
	})
	r.awaitRecord(ctx, t, "final-answer-marked", drawnCeiling, ofTarget)

	r.judgeFocus(ctx, t, driver, "the typed prompt", before)
	r.finish(ctx, t)
}
