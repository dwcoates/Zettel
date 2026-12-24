//go:build integration

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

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
// The ingress's place in a handover is the handover test's case
// (drain_rollout_test.go).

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
