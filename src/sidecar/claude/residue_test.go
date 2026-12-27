package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/tail"
)

// ---- ruling R-S4: a w* spool is DECLARED residue, not a classification failure ----

func declaredResidueHandlerFor(t *testing.T) *declaredResidueHandler {
	t.Helper()
	log := logging.New(io.Discard, io.Discard).With(logging.Context{Component: "declared-residue-test"})
	return newDeclaredResidueHandler(workflowSpoolKind, log)
}

func TestAWorkflowSpoolLandsAsItsDeclaredVendorKind(t *testing.T) {
	// Arrange. Workflow is KICKED this wave, so the conversion deliberately does
	// not exist. The bytes are still ingested WHOLE, under a kind that says so —
	// the day workflow ingestion lands, every one of these rows is findable by
	// it, which an `unparsed` row saying "no conversion could be selected" would
	// never be.
	h := declaredResidueHandlerFor(t)
	ctx := &tail.Context{
		Path: "/private/tmp/w1.output", FileID: "16777232:41", TaskID: "w1",
		Kind: tail.KindWorkflowSpool,
	}

	// Act.
	got := h.Handle([]tail.Frame{{Raw: []byte("journal bytes"), Offset: 0}}, ctx)

	// Assert.
	if len(got) != 1 {
		t.Fatalf("entries = %d, want one per frame", len(got))
	}
	v := got[0].GetAgentUpdate().GetUnservedItem().GetVendorSpecific()
	if v == nil {
		t.Fatalf("entry = %v, want the vendor_specific arm, not unparsed", got[0])
	}
	if v.GetKind() != "spool/workflow" {
		t.Fatalf("kind = %q, want the declared %q", v.GetKind(), "spool/workflow")
	}
}

func TestAWorkflowSpoolIsKeyedByItsFileCoordinates(t *testing.T) {
	// Arrange. R-S4 pins the key: a spool's bytes are a byte RANGE, not a
	// record, so there is no vendor uuid the other plane could agree on and the
	// row is keyed by where it lives.
	h := declaredResidueHandlerFor(t)
	ctx := &tail.Context{Path: "/private/tmp/w1.output", FileID: "16777232:41", TaskID: "w1"}

	// Act.
	got := h.Handle([]tail.Frame{{Raw: []byte("more"), Offset: 128}}, ctx)

	// Assert.
	if want := "residue:file:/private/tmp/w1.output:128"; got[0].GetUpsertKey() != want {
		t.Fatalf("upsert key = %q, want %q", got[0].GetUpsertKey(), want)
	}
}

func TestAWorkflowSpoolCarriesItsBytesWhole(t *testing.T) {
	// Arrange. Nothing on disk is dropped, whatever this wave converts.
	h := declaredResidueHandlerFor(t)
	ctx := &tail.Context{Path: "/private/tmp/w1.output", FileID: "16777232:41", TaskID: "w1"}

	// Act.
	got := h.Handle([]tail.Frame{{Raw: []byte("the workflow said this"), Offset: 0}}, ctx)

	// Assert.
	raw := got[0].GetAgentUpdate().GetUnservedItem().GetVendorSpecific().GetRaw()
	if raw.GetFields()["output"].GetStringValue() != "the workflow said this" {
		t.Fatalf("raw = %v, want the spool's bytes whole", raw)
	}
}

func TestAWorkflowSpoolIsNeverAPageLine(t *testing.T) {
	// Arrange. Residue is by construction not servable: it must never reach a
	// book, or a kicked feature would show up in a conversation as itself.
	h := declaredResidueHandlerFor(t)
	ctx := &tail.Context{Path: "/private/tmp/w1.output", FileID: "16777232:41", TaskID: "w1"}

	// Act.
	got := h.Handle([]tail.Frame{{Raw: []byte("x"), Offset: 0}}, ctx)

	// Assert.
	if got[0].GetAgentUpdate().GetServeableFrame() != nil {
		t.Fatal("a workflow spool reached a page; workflow is kicked and its bytes are residue")
	}
}

func TestAWorkflowsTerminalCarriesWhatItsSpoolSaidBeforeThisProcess(t *testing.T) {
	// Arrange: a process that joined the spool past its first line, and read one batch.
	const before, after = "before the restart\n", "after\n"
	spool := filepath.Join(t.TempDir(), "w1.output")
	if err := os.WriteFile(spool, []byte(before+after), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	h := declaredResidueHandlerFor(t)
	ctx := &tail.Context{Path: spool, FileID: "16777232:41", TaskID: "w1", BytesObserved: int64(len(before + after))}
	h.Handle([]tail.Frame{{Raw: []byte(after), Offset: int64(len(before))}}, ctx)

	// Act.
	got := h.CancelTerminal("w1", "toolu_w1", "sess-1", 1700)

	// Assert.
	output := got[0].GetAgentUpdate().GetBash().GetFrame().GetSuccess().GetInterrupted().GetOutput().GetText()
	if output.GetStdout() != before+after || output.GetWhole() == nil {
		t.Fatalf("output = %v, want the whole spool", output)
	}
}

func TestAWorkflowBatchWhoseSpoolsPastCannotBeReadStillLands(t *testing.T) {
	// Arrange: the batch lies past the start of a spool that is gone.
	var written bytes.Buffer
	log := logging.New(&written, io.Discard).With(logging.Context{Component: "declared-residue-test"})
	h := newDeclaredResidueHandler(workflowSpoolKind, log)
	ctx := &tail.Context{Path: filepath.Join(t.TempDir(), "w1.output"), FileID: "16777232:41", TaskID: "w1", BytesObserved: 128}

	// Act.
	got := h.Handle([]tail.Frame{{Raw: []byte("more"), Offset: 124}}, ctx)

	// Assert.
	if len(got) != 1 {
		t.Fatalf("entries = %d, want the batch's bytes stored all the same", len(got))
	}
	if h.Read() {
		t.Error("the handler holds an output that lacks what came before the batch")
	}
	if !strings.Contains(written.String(), `"level":"error"`) || !strings.Contains(written.String(), "w1.output") {
		t.Errorf("log = %q, want the failed read stated at error with its spool", written.String())
	}
}
