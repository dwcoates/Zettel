//go:build realtest

package realtest

import (
	"context"
	"fmt"
	"testing"
)

// REALTEST 4: SWITCH BETWEEN WORKSPACES.
//
// What only real keys show: the switch chords pass through macOS and evil,
// reach the editor, and land on the neighboring row the sidebar draws. It
// switches right and back, so the selection ends where it began, and creates,
// finishes, renames and kills nothing.

// switchWorld is what the sidebar draws and where its selection stands.
type switchWorld struct {
	Rows       [][]string `json:"rows"`
	Selected   string     `json:"selected"`
	Section    string     `json:"section"`
	Pending    bool       `json:"pending"`
	Minibuffer int        `json:"minibuffer"`
}

func (r *run) switchWorld(ctx context.Context, t *testing.T) switchWorld {
	t.Helper()
	var world switchWorld
	r.read(ctx, t, &world, fmt.Sprintf(`(list (cons 'rows (vconcat (mapcar (lambda (row)
                     (vector (plist-get row :name) (plist-get (plist-get row :ref) :id))) (%s))))
      (cons 'selected (or (%s) ""))
      (cons 'section (format "%%s" (%s)))
      (cons 'pending (if (%s) t :json-false))
      (cons 'minibuffer (minibuffer-depth)))`,
		reliedFunction("drawn-rows"), reliedFunction("selected-id"),
		reliedFunction("shown-section"), reliedFunction("pending-selection")))
	return world
}

func TestRealtestSwitchBetweenWorkspaces(t *testing.T) {
	ctx := context.Background()
	r := beginRun(ctx, t, "realtest-4", "Realtest 4 — switch between workspaces")

	if !r.client.Alive(ctx) {
		r.coldStart(ctx, t)
		r.awaitStartup(ctx, t)
	}

	// EVERY REFUSAL COMES BEFORE THE FIRST KEY.
	world := r.switchWorld(ctx, t)
	if world.Minibuffer != 0 {
		t.Fatalf("refusing: a minibuffer is up, so a key pressed now would answer its question")
	}
	if world.Section != ":open" {
		t.Fatalf("refusing: the sidebar shows the %s section, not the open workspaces", world.Section)
	}
	if world.Pending {
		t.Fatalf("refusing: a switch is still unanswered")
	}
	if len(world.Rows) < 3 {
		t.Fatalf("refusing: the sidebar draws %d row(s), and with fewer than 3 the left and the right neighbor are one row",
			len(world.Rows))
	}
	at := -1
	for i, row := range world.Rows {
		if row[1] == world.Selected {
			at = i
		}
	}
	if at < 0 {
		t.Fatalf("refusing: the selection %q is on no row the sidebar draws", world.Selected)
	}
	start, right := world.Rows[at], world.Rows[(at+1)%len(world.Rows)]

	before := r.frontmost(ctx, t)
	driver := r.keyDriver(ctx, t)

	r.switchTo(ctx, t, driver, "switch-right", 1, start, right)
	r.switchTo(ctx, t, driver, "switch-left", -1, right, start)

	r.judgeFocus(ctx, t, driver, "the switch chords", before)
	r.finish(ctx, t)
}

// switchTo presses the chords of binding and requires the step the editor
// records to go from the row `from` to the row `to`, to complete, and to leave
// the selection there.
func (r *run) switchTo(ctx context.Context, t *testing.T, driver *KeyDriver, binding string, n int,
	from, to []string) {
	t.Helper()
	pressed := len(r.records(t))
	r.press(ctx, t, driver, reliedChords(binding)...)

	var step record
	if !await(ctx, switchCeiling, func() bool {
		var ok bool
		for _, rec := range r.records(t)[min(pressed, len(r.records(t))):] {
			if rec.Template == reliedRecord("cycle") && rec.field("op") == reliedValue("cycle-op") &&
				rec.field("n") == fmt.Sprint(n) {
				step, ok = rec, true
			}
		}
		return ok
	}) {
		t.Fatalf("the chord of %s reached Emacs and no step of %d was recorded within %s", binding, n, switchCeiling)
	}
	if step.field("from") != from[0] || step.field("target") != to[0] {
		t.Fatalf("%s stepped from %q to %q; the sidebar draws %q beside %q",
			binding, step.field("from"), step.field("target"), to[0], from[0])
	}
	if !await(ctx, switchCeiling, func() bool {
		world := r.switchWorld(ctx, t)
		_, done := firstRecord(r.records(t), reliedRecord("switch-complete"),
			func(rec record) bool { return rec.field("ws") == to[0] })
		return done && !world.Pending && world.Selected == to[1]
	}) {
		t.Fatalf("the switch to %q did not complete with the selection on it within %s", to[0], switchCeiling)
	}
	r.note(t, "%s stepped from %q to %q, the neighboring row the sidebar draws", binding, from[0], to[0])
}
