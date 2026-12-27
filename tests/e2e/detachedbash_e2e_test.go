// detachedbash_e2e_test.go — a detached shell, end to end: the spool the fake
// SDK's `src/fake/scenarios/shell.ts` writes, tailed by the REAL sidecar,
// joined in the REAL store with the turn the shim streamed, and drawn as
// daemon FeedRow frames over the real zettel.v1 wire.
//
// A detached shell's spool is a delta stream ended by its `EXIT=<code>` line.
// The capture this drives is `bash-detached`, whose prompt is "!bash-detach".
package e2e

import (
	"strings"
	"testing"

	"zettel/e2e/kit/stack"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"connectrpc.com/connect"

	"zettel/daemon/integration/harness"
)

// openRootFeed opens a workspace's root feed and answers its page and a
// tailing watch, which the caller closes. Distinct from AwaitTurnEnded's
// one-shot open (kit/stack/world.go), which waits for one terminal row: a step
// that reads several rows, or several successive states of one, opens it here.
func openRootFeed(t *testing.T, w *stack.World, ws *workspacev1.WorkspaceRef) ([]*frontendv1.FeedRow, *harness.Stream[*frontendv1.FeedRow]) {
	t.Helper()
	opened, err := w.Client().OpenFeed(w.Ctx(), connect.NewRequest(&zettelv1.OpenFeedRequest{Workspace: ws}))
	if err != nil {
		t.Fatalf("OpenFeed: %v", err)
	}
	success := opened.Msg.GetSuccess()
	if success == nil {
		t.Fatalf("OpenFeed = %v, want success", opened.Msg)
	}
	stream := w.WatchFeedOn(w.Client(), success.GetWatch())
	return success.GetPage().GetSuccess().GetRows(), stream
}

// THE SHELL BUBBLE IS A FEED (feed.proto, FeedRow.shell_head and
// FeedRow.detached_shell; landed by ac808eb57, "fold the detached shell into
// ONE canonical bubble", 2026-09-14). A detached shell draws TWO rows, never
// one:
//
//   - its HEAD (FeedRow.shell_head) on the PARENT feed — the command, the
//     clock and the state (live or settled), and NO spool;
//   - its spool BODY (FeedRow.detached_shell) on the shell's OWN sub-feed,
//     which the head row's own FeedId addresses — OpenFeed on that id is what
//     a client does when it expands the bubble.
//
// `detached_shell` is therefore never a top-level row, and a test that waits
// for one on the root feed waits until its bound expires. That is exactly
// what every detached test in this file did until the helpers below replaced
// the one that looked for it; src/daemon/integration made the same correction in
// e70d3068d.

// dbShellHead answers the row's shell HEAD when its drawn command line
// contains `commandSubstring`, and nil for any other row.
//
// Matching by command SUBSTRING rather than by FeedId: the row's FeedId is
// daemon-minted and opaque, and this suite never decodes one — the drawn
// command line is the one stable anchor a caller can name in advance.
func dbShellHead(row *frontendv1.FeedRow, commandSubstring string) *frontendv1.FeedShell {
	head := row.GetShellHead()
	if head == nil || !strings.Contains(head.GetCommand().GetText(), commandSubstring) {
		return nil
	}
	return head
}

// dbAwaitShellHead drives a root feed (its already-served initial page, then
// its tail) until the shell HEAD whose command contains `commandSubstring`
// reaches a state `accept` takes, and answers that head's ROW — the row, not
// only the shell, because its FeedId is the address of the bubble's body.
//
// EVERY HELPER HERE BOUNDS ITS OWN WAIT (w.WaitCtx), never a context its
// caller hands it: harness.DefaultTimeout bounds ONE wait, and a step that
// spent one context on its live head, its first line, its settle and its
// last line charged the settle for every wait before it. Under the gate's
// load that ran TestSubagents/BashDetachedStartAndComplete's settle out of
// its bound (5.001s granted of 6.731s wall, 2026-11-24) though no single
// wait was slow.
func dbAwaitShellHead(
	t *testing.T,
	w *stack.World,
	initial []*frontendv1.FeedRow,
	stream *harness.Stream[*frontendv1.FeedRow],
	commandSubstring, what string,
	accept func(*frontendv1.FeedShell) bool,
) *frontendv1.FeedRow {
	t.Helper()
	check := func(row *frontendv1.FeedRow) bool {
		head := dbShellHead(row, commandSubstring)
		return head != nil && accept(head)
	}
	// THE PAGE IS READ NEWEST-LAST, so the LAST matching row is the head as it
	// now stands: an upserted head can appear once per push in a replayed
	// page, and an earlier copy may be a state it has since left.
	var found *frontendv1.FeedRow
	for _, row := range initial {
		if dbShellHead(row, commandSubstring) != nil {
			found = row
		}
	}
	if found != nil && check(found) {
		return found
	}
	ctx, cancel := w.WaitCtx()
	defer cancel()
	return harness.AwaitView(t, ctx, stream, what+" ("+commandSubstring+")", check)
}

// dbOpenShellBody opens a shell bubble's own sub-feed — addressed by the head
// row's FeedId, exactly as a client expanding the bubble does — and answers
// its initial page plus a tailing watch. The caller closes the stream.
func dbOpenShellBody(t *testing.T, w *stack.World, ws *workspacev1.WorkspaceRef, head *frontendv1.FeedRow) ([]*frontendv1.FeedRow, *harness.Stream[*frontendv1.FeedRow]) {
	t.Helper()
	opened, err := w.Client().OpenFeed(w.Ctx(), connect.NewRequest(&zettelv1.OpenFeedRequest{
		Workspace: ws,
		Feed:      head.GetId(),
	}))
	if err != nil {
		t.Fatalf("OpenFeed(the shell bubble's sub-feed): %v", err)
	}
	success := opened.Msg.GetSuccess()
	if success == nil {
		t.Fatalf("OpenFeed(the shell bubble's sub-feed) = %v, want success: the head's own FeedId addresses its body", opened.Msg)
	}
	return success.GetPage().GetSuccess().GetRows(), w.WatchFeedOn(w.Client(), success.GetWatch())
}

// dbAwaitShellSpool drives a shell bubble's sub-feed until its spool BODY
// carries `spoolSubstring`, and answers the whole spool text as drawn.
func dbAwaitShellSpool(
	t *testing.T,
	w *stack.World,
	initial []*frontendv1.FeedRow,
	stream *harness.Stream[*frontendv1.FeedRow],
	spoolSubstring string,
) string {
	t.Helper()
	var spool string
	check := func(row *frontendv1.FeedRow) bool {
		body := row.GetDetachedShell().GetShell()
		if body == nil || !strings.Contains(body.GetSpool().GetText(), spoolSubstring) {
			return false
		}
		spool = body.GetSpool().GetText()
		return true
	}
	for _, row := range initial {
		if check(row) {
			return spool
		}
	}
	ctx, cancel := w.WaitCtx()
	defer cancel()
	harness.AwaitView(t, ctx, stream, "the shell bubble's spool body carrying "+spoolSubstring, check)
	return spool
}

// dbExitedZero reports whether a shell settled by exiting 0.
func dbExitedZero(s *frontendv1.FeedShellSettled) bool {
	return s.GetOutcome() != nil && s.GetExit() != nil && s.GetExit().GetCode() == 0
}

// dbResponseMarkdown finds the row named by id among rows and answers its
// settled response markdown, failing the test loudly if no such row exists or
// it never settled.
func dbResponseMarkdown(t *testing.T, rows []*frontendv1.FeedRow, id *frontendv1.FeedId) string {
	t.Helper()
	if id == nil {
		t.Fatalf("dbResponseMarkdown: nil FeedId (turn concluded with no Answer)")
	}
	for _, row := range rows {
		if row.GetId().GetValue() != id.GetValue() {
			continue
		}
		resp := row.GetActivity().GetResponse()
		if resp == nil {
			t.Fatalf("row %s is not a response activity: %v", id.GetValue(), row)
		}
		success := resp.GetSuccess()
		if success == nil {
			t.Fatalf("response row %s has no settled Success prose (result=%v)", id.GetValue(), resp.GetResult())
		}
		return success.GetProse().GetProse().GetSource().GetMarkdown()
	}
	t.Fatalf("no feed row found with FeedId %s", id.GetValue())
	return ""
}

// testBashDetachedStartAndComplete proves a prompt's whole round trip and the
// detached shell that outlives it: the turn concludes with its answer drawn
// and both producers' records durable, while the shell its Bash call left
// running is drawn live, grows from its spool, and settles on its own.
//
// THE DETACH GATE IS WHAT MAKES "LIVE GROWTH" A FACT RATHER THAN A RACE. The
// fake writes its whole spool within a few scheduler ticks, so without the
// gate the sidecar may read every line and the terminator in ONE poll and the
// bubble is never observably live with output. The shared World's vendor
// appends `line-1` and PARKS until ReleaseDetachedShell, so the rest of the
// spool and its settle can only follow this step's own act.
//
// Seam: shell-spool
// Seam: prompt-round-trip
func testBashDetachedStartAndComplete(t *testing.T) {
	// Arrange. Detached work outliving its turn opens a health fault, which
	// is the shape this step provokes.
	w := stack.SharedWorld(t)
	ws := w.NewWorkspace(t)
	w.ExpectWarningsFor(ws, "daemon.health.open_fault")
	initial, stream := openRootFeed(t, w, ws)
	defer stream.Close()

	// Act: the turn runs to its end, durable in the store.
	turn := stack.DriveScenarioToCompletion(t, w, ws, w.DefaultConfigDir, "bash-detach")

	// Assert: the turn concluded, and its answer is drawn.
	page, later := openRootFeed(t, w, ws)
	later.Close()
	concluded := stack.TurnEndedRow(t, page, turn).GetConcluded()
	if concluded == nil {
		t.Fatalf("turn %s ended %v, want concluded", turn.GetValue(), stack.TurnEndedRow(t, page, turn))
	}
	if dbResponseMarkdown(t, page, concluded.GetAnswer()) == "" {
		t.Fatalf("concluded turn's answer settled with empty markdown")
	}

	// Assert: the bubble is drawn LIVE while the run is parked on the gate,
	// and its body already carries the first line: spool growth under a head
	// that has not settled. The command is BASH_DETACH's default, matched by
	// a substring of its loop.
	const command = "for i in 1 2 3"
	head := dbAwaitShellHead(t, w, initial, stream, command, "the live detached shell head",
		func(sh *frontendv1.FeedShell) bool { return sh.GetLive() != nil })
	bodyInitial, body := dbOpenShellBody(t, w, ws, head)
	defer body.Close()
	if got := dbAwaitShellSpool(t, w, bodyInitial, body, "line-1"); strings.Contains(got, "line-3") {
		t.Fatalf("the parked run's spool body = %q already carries line-3; the detach gate did not hold the run", got)
	}

	// Act: release the parked run.
	w.ReleaseDetachedShell(t)

	// Assert: the head settles with exit 0, and the body grows to the last
	// line the scenario appended.
	settled := dbAwaitShellHead(t, w, nil, stream, command, "the detached shell head settled with exit 0",
		func(sh *frontendv1.FeedShell) bool { return sh.GetSettled() != nil && dbExitedZero(sh.GetSettled()) })
	if settled.GetId().GetValue() != head.GetId().GetValue() {
		t.Errorf("the settled head is row %q, want the live head's own row %q: a settle re-pushes ONE head",
			settled.GetId().GetValue(), head.GetId().GetValue())
	}
	dbAwaitShellSpool(t, w, nil, body, "line-3")
}
