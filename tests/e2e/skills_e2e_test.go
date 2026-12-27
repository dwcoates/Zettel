// skills_e2e_test.go — the `skill-invocation` golden
// (agent-shim/claude/shim/testdata/captures/MANIFEST.md), end to end, as the
// step in which both planes write one card into one real store.
//
// The document asserted below is the REAL shim's `skillDocument` template
// (agent-shim/claude/shim/src/fake/scenarios/skills.ts), reproduced only as
// the expected value and never written to a transcript or a store by the test.
// "A skill IS a markdown document, so it is carried and rendered as one"
// (proto/src/conversation/v1/agent_activity.proto, AgentSkillDocument), so it
// is compared byte for byte.
package e2e

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"zettel/e2e/kit/stack"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"

	"zettel/daemon/integration/harness"
)

// expectedSkillDocument reproduces, byte for byte, the DOCUMENT body the real
// shim's fake vendor writes for a given skill name
// (agent-shim/claude/shim/src/fake/scenarios/skills.ts's own skillDocument
// function, reproduced here as a Go literal template so this test asserts
// against the real fake-SDK's own distinctive body rather than a fabricated
// one).
func expectedSkillDocument(skill string) string {
	return fmt.Sprintf(
		"Base directory for this skill: /w/s/.claude/skills/%s\n\n# %s\n\nThe offline skill's instructions, as the vendor injects them.",
		skill, skill,
	)
}

// awaitSkillLoadedRow answers the turn's skill row once it carries the loaded
// arm (daemon.md "SKILL CARD (windows are dead)": "a Skill invocation's bubble
// is populated from exactly the TWO shim messages -- the invocation and the
// skill document content"): from the feed's page, where a turn that has ended
// ordinarily already holds it, or from its tail.
func awaitSkillLoadedRow(t *testing.T, w *stack.World, ws *workspacev1.WorkspaceRef, turn *conversationv1.TurnId) *frontendv1.FeedRow {
	t.Helper()
	page, stream := openRootFeed(t, w, ws)
	defer stream.Close()
	isSkillLoaded := func(row *frontendv1.FeedRow) bool {
		return row.GetTurn().GetValue() == turn.GetValue() && row.GetActivity().GetSkill().GetLoaded() != nil
	}
	for _, row := range page {
		if isSkillLoaded(row) {
			return row
		}
	}
	ctx, cancel := w.WaitCtx()
	defer cancel()
	return harness.AwaitView(t, ctx, stream, "the loaded skill card for turn "+turn.GetValue(), isSkillLoaded)
}

// skillCards answers the distinct skill cards the feed's page holds for the
// turn. A card is one FeedId, however many states of it the page replays.
func skillCards(t *testing.T, w *stack.World, ws *workspacev1.WorkspaceRef, turn *conversationv1.TurnId) []string {
	t.Helper()
	page, stream := openRootFeed(t, w, ws)
	stream.Close()
	var cards []string
	for _, row := range page {
		id := row.GetId().GetValue()
		if row.GetTurn().GetValue() == turn.GetValue() && row.GetActivity().GetSkill() != nil && !slices.Contains(cards, id) {
			cards = append(cards, id)
		}
	}
	return cards
}

// testSkillInvocation drives the `skill-invocation` golden's bare form
// ("!skill", which the fake's skillInvocationOf resolves to "fake-skill") and
// is the one step in which both planes meet in a real store: the shim's
// stream and the sidecar's transcript write one card under one key, and the
// page holds that one card. How often it was drawn settled is not asserted,
// though each redraw is a push on the feed's stream: the count is no contract,
// since the second plane's write may restate the settled card. The sidecar's
// record of that read is forwarded to the daemon and filed in the workspace's
// own log.
//
// Seam: skill
// Seam: two-plane-episode
func testSkillInvocation(t *testing.T) {
	const skill = "fake-skill"
	// Arrange
	w := stack.SharedWorld(t)
	ws := w.NewWorkspace(t)

	// Act: through the daemon's real SubmitPrompt, to the real shim's
	// `--fake` vendor, to a durable store write.
	turn := stack.DriveDocumentedPrompt(t, w, ws, w.DefaultConfigDir, "!skill")

	// Assert: the feed settles into a loaded skill card whose document is
	// this skill's own distinctive body (never a fabricated one), and whose
	// invocation line at least names the invoked skill.
	row := awaitSkillLoadedRow(t, w, ws, turn)
	loaded := row.GetActivity().GetSkill().GetLoaded()
	if got, want := loaded.GetDocument().GetMarkdown(), expectedSkillDocument(skill); got != want {
		t.Errorf("loaded skill document =\n%q\nwant (this skill's own distinctive body)\n%q", got, want)
	}

	// The invocation line is composed by the daemon (feed.proto: "the line a
	// user would have typed"), whose own tests pin its wording.
	if inv := row.GetActivity().GetSkill().GetInvocation().GetText(); !strings.Contains(inv, skill) {
		t.Errorf("skill invocation line = %q, want it to name the invoked skill %q", inv, skill)
	}

	// The fake always declares allowances for the invoked skill (skills.ts's
	// SKILL scenario sets `allowedTools` unconditionally), so the loaded
	// card's allowances line must be present (feed.proto: "UNSET when the
	// skill declared none; absence draws no line, never an empty one" --
	// the converse of that rule is what this checks: the skill here DID
	// declare allowances, so the field must be set).
	if loaded.GetAllowances() == nil {
		t.Errorf("loaded skill card's allowances = nil, want the fake's declared allowedTools to have produced one")
	}

	// ONE CARD, NOT ONE PER PLANE: the turn has ended and the sidecar has
	// committed its transcript, so a plane that keyed the call its own way
	// shows here as a second card.
	if cards, want := skillCards(t, w, ws, turn), []string{row.GetId().GetValue()}; !slices.Equal(cards, want) {
		t.Errorf("the page's skill cards for the turn = %q, want the loaded one alone, %q", cards, want)
	}

	// THE SIDECAR'S DIAGNOSTICS REACH THE WORKSPACE'S OWN LOG: it reads the
	// daemon's address and roster and forwards what it says of this
	// workspace's transcript, and the daemon files it there. Its level is not
	// matched: while the sidecar catches up at boot it is DEBUG, then INFO.
	w.Daemon.AwaitLogRecord(harness.WorkspaceLogPath(ws.GetDir(), "sidecar"), "the sidecar's forwarded record of reading the turn's transcript", func(r harness.LogRecord) bool {
		return r.Operation == "tail-pickup" && r.WorkspaceID == ws.GetId()
	})
}
