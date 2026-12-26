//go:build integration

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"
)

// heldingress_test.go exercises the held-prompt ingress
// ($ZETTEL_STATE_DIR/held-prompts/, ARCHITECTURE.md "heldingress"): the durable place a client leaves a prompt it could not hand
// to a live daemon. Every entry is submitted through SubmitPrompt's own body
// under its own idempotency key, so these tests assert the rpc's own visible
// effects -- the held tray, StartTurn, the duplicate answer.

// heldWrite drops one held-prompt entry under its contracted name, through a
// dot-prefixed temporary name and a rename, exactly as a producer writes it.
func heldWrite(t *testing.T, stateDir, name, projectDir, key, prompt string) string {
	t.Helper()
	return heldWriteReferring(t, stateDir, name, projectDir, key, prompt, nil)
}

// heldWriteReferring is heldWrite of a prompt sent while REFERENCE was what it
// referred to, nil for nothing.
func heldWriteReferring(t *testing.T, stateDir, name, projectDir, key, prompt string, reference *zettelv1.HostWorkspaceNextPromptReference) string {
	t.Helper()
	saidJSON, err := protojson.Marshal(said(prompt))
	if err != nil {
		t.Fatalf("encode said: %v", err)
	}
	entry := map[string]any{
		"version":         1,
		"project_dir":     projectDir,
		"idempotency_key": key,
		"origin":          conversationv1.PromptOrigin_PROMPT_ORIGIN_USER_SENT.String(),
		"said":            json.RawMessage(saidJSON),
		"queued_at":       "2026-09-28T12:00:00Z",
	}
	if reference != nil {
		referenceJSON, err := protojson.Marshal(reference)
		if err != nil {
			t.Fatalf("encode the reference: %v", err)
		}
		entry["reference"] = json.RawMessage(referenceJSON)
	}
	body, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("encode the entry: %v", err)
	}
	dir := filepath.Join(stateDir, "held-prompts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir the held-prompt ingress: %v", err)
	}
	path := filepath.Join(dir, name)
	tmp := filepath.Join(dir, "."+name+".tmp")
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		t.Fatalf("write %s: %v", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatalf("rename %s: %v", path, err)
	}
	return path
}

// assertIngressEmpty fails when any entry is still in the ingress.
func assertIngressEmpty(t *testing.T, stateDir string) {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(stateDir, "held-prompts", "held*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("entries left in the ingress = %v, want every ingested entry removed", left)
	}
}

// TestDuringAHandoverOnlyTheServingDaemonIngestsAHeldPrompt pins the ingress's
// place in a handover. The ingress submits through the prompt handler directly,
// so the server's transferring_away / not_yet_adopted refusals never reach it:
// ONLY THE DAEMON THAT SERVES may take it. An entry written after the transfer
// and before the adoption is taken by neither daemon -- the incumbent's handover
// has begun, the successor is still joining -- and once the successor serves it
// takes the entry, exactly once, and delivers it as the held prompt it is.
func TestDuringAHandoverOnlyTheServingDaemonIngestsAHeldPrompt(t *testing.T) {
	t.Parallel()
	// Arrange: a running turn, so the move carries it and the ingested prompt
	// is held behind it on the successor.
	selfRepo, d := drainSelfRepoDaemon(t, adoptAwaitsParticipantsEnv)
	f := drainOpenWorkspace(t, d)
	f.shim.ExpectStartSession()
	f.shim.ExpectWatchSession()
	host := d.WatchHost(f.ws)
	harness.AwaitHostView(t, d.Ctx(), host, "the fresh host push")
	if first := f.submit("first", "k-handover-running", conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT); first.GetSuccess() == nil {
		t.Fatalf("SubmitPrompt(first) = %v, want the turn accepted", first)
	}
	f.shim.ExpectStartTurn()
	daemonStream := d.WatchDaemonStream()
	drainTriggerDeploy(t, d, selfRepo, harness.DeployStaleDaemon)
	announced := harness.AwaitView(t, d.Ctx(), daemonStream, "shutdown_announced", func(r *zettelv1.WatchDaemonResponse) bool {
		return r.GetShutdownAnnounced() != nil
	}).GetShutdownAnnounced()
	harness.AwaitView(t, d.Ctx(), host, "transferred", func(r *zettelv1.WatchHostWorkspaceResponse) bool {
		return r.GetTransferred() != nil
	})
	d.AwaitLogRecord(d.RunLogPath(), "the incumbent leaving the intake", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.heldingress.gate" && r.Level == "info" &&
			strings.Contains(r.Message, "does not serve")
	})

	// Act: the client writes a prompt while neither daemon serves the workspace.
	path := heldWrite(t, d.StateDir, "held_20260928T120001.000000001_aaaaaaaa_k-handover.json", f.ws.GetDir(), "k-handover", "written mid-handover")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the entry: %v", err)
	}

	// Assert: neither daemon takes it.
	d.ExpectFileUnchanged(path, string(body))

	// Act: the participants adopt, and the successor serves.
	successor := drainDial(announced.GetAddress())
	if resp, err := successor.AdoptHostWorkspace(d.Ctx(), connect.NewRequest(&zettelv1.AdoptHostWorkspaceRequest{Workspace: f.ws})); err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("AdoptHostWorkspace = (%v, %v), want a success", resp, err)
	}
	if resp, err := successor.AdoptWebWorkspace(d.Ctx(), connect.NewRequest(&zettelv1.AdoptWebWorkspaceRequest{Workspace: f.ws})); err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("AdoptWebWorkspace = (%v, %v), want a success", resp, err)
	}

	// Assert: the successor, and only the successor, ingested it.
	ingested := d.AwaitLogRecord(harness.WorkspaceLogPath(f.ws.GetDir(), "daemon"), "the successor's ingest", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.heldingress.ingest" && r.Level == "info" && r.Context["idempotency_key"] == "k-handover"
	})
	if ingested.PID == d.PID() {
		t.Fatalf("the incumbent (pid %d) ingested the entry after its handover began; only the serving daemon may", d.PID())
	}
	assertIngressEmpty(t, d.StateDir)

	// Act: the carried turn ends on the successor's watch.
	f.shim.PushAgentFrame(mainAgent, successFrame(mainAgent, nil))

	// Assert: delivered once, as its own turn.
	if st := f.shim.ExpectStartTurn(); text(st.GetSaid()) != "written mid-handover" {
		t.Fatalf("delivered = %q, want the prompt written mid-handover", text(st.GetSaid()))
	}
	// The barrier is the successor's: the workspace is its now.
	expectRPCCountAfter(t, func() map[string]uint64 { return harness.AwaitIdleAt(t, d.Ctx(), successor) }, f.shim, harness.RPCStartTurn, 2)
	if code := d.AwaitExit(); code != 0 {
		t.Fatalf("the incumbent's exit code = %d, want an orderly 0", code)
	}
}

// shutdownNow stands the daemon down the way a bounce does: every session
// forced down, then the exit.
func shutdownNow(t *testing.T, d *harness.Daemon) {
	t.Helper()
	resp, err := d.Client().UpdateShutdownSchedule(d.Ctx(), connect.NewRequest(&zettelv1.UpdateShutdownScheduleRequest{
		Action: &zettelv1.UpdateShutdownScheduleRequest_Now{Now: &zettelv1.UpdateShutdownScheduleNow{
			Reason: drainReasonOperator("emacs"),
		}},
	}))
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("UpdateShutdownSchedule{now} = (%v, %v), want a success", resp, err)
	}
	d.AwaitExit()
}

func TestAHeldPromptWhoseReferenceIsGoneIsSetAsideOnceThePersonPromptsAgain(t *testing.T) {
	t.Parallel()
	// Arrange: a held reply to a row the conversation does not have.
	f := newCanonical(t)
	f.d.ExpectWarnings("daemon.heldingress.lost_reference")
	name := "held-ref_20260928T120001.000000001_aaaaaaaa_k-r1.json"
	heldWriteReferring(t, f.d.StateDir, name, f.ws.GetDir(), "k-r1", "about that", &zettelv1.HostWorkspaceNextPromptReference{
		Reference: &zettelv1.HostWorkspaceNextPromptReference_Reply{Reply: &zettelv1.HostWorkspaceNextPromptReferenceReply{
			Row: &frontendv1.FeedId{Value: "a row that is gone"},
		}},
	})
	log := harness.WorkspaceLogPath(f.ws.GetDir(), "daemon")
	f.d.AwaitLogRecord(log, "the lost reference", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.heldingress.lost_reference" && r.Context["idempotency_key"] == "k-r1"
	})

	// Act
	f.submit("never mind", "k-next", origin)

	// Assert: the person's prompt is the only one delivered, and the held
	// one's words are kept aside.
	if st := f.shim.ExpectStartTurn(); text(st.GetSaid()) != "never mind" {
		t.Fatalf("delivered = %q, want the person's own prompt", text(st.GetSaid()))
	}
	f.d.AwaitLogRecord(log, "the set aside entry", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.heldingress.quarantine" && r.Context["idempotency_key"] == "k-r1"
	})
	assertIngressEmpty(t, f.d.StateDir)
	if _, err := os.Stat(filepath.Join(f.d.StateDir, "held-prompts", "quarantine", name)); err != nil {
		t.Fatalf("the set aside entry: %v, want it readable in quarantine/", err)
	}
}
