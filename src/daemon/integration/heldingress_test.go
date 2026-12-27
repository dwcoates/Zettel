//go:build integration

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	conversationv1 "zettel/proto/conversation/v1"
)

// heldingress_test.go writes to and reads the held-prompt ingress
// ($ZETTEL_STATE_DIR/held-prompts/, ARCHITECTURE.md "heldingress"): the durable
// place a client leaves a prompt it could not hand to a live daemon. The one
// test that needs a running daemon there is the handover's, whose case the
// ingress is (drain_rollout_test.go).

// heldWrite drops one held-prompt entry under its contracted name, through a
// dot-prefixed temporary name and a rename, exactly as a producer writes it.
func heldWrite(t *testing.T, stateDir, name, projectDir, key, prompt string) string {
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
