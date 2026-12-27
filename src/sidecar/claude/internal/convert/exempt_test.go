package convert

// exempt_test.go — the exempt set agrees with the cross-language list, never
// overlaps a modeled tool, and drops a unit without losing the launch it names.

import (
	"maps"
	"slices"
	"testing"
)

func TestTheExemptSetIsExactlyTheSharedList(t *testing.T) {
	// Arrange. The shim asserts its own set against the same file, so a tool
	// exempted in one producer alone fails here or there.
	var vocab struct {
		Tools []string `json:"tools"`
	}
	readVocab(t, "exempt-tools.json", &vocab)
	want := slices.Sorted(slices.Values(vocab.Tools))

	// Act.
	got := slices.Sorted(maps.Keys(exemptTools))

	// Assert.
	if !slices.Equal(got, want) {
		t.Fatalf("exempt tools = %v, want exactly src/proto/vocab/exempt-tools.json's %v", got, want)
	}
}

func TestNoExemptToolIsAlsoModeled(t *testing.T) {
	for name := range exemptTools {
		// Act.
		kind, known := classifyTool(name)

		// Assert.
		if known {
			t.Errorf("%s is exempt and also classified as kind %v; it must be one or the other", name, kind)
		}
	}
}

func TestAnExemptWorkflowsLaunchIsStillReported(t *testing.T) {
	// Arrange. The unit is dropped, but the run's spool is attributed from this
	// result and nowhere else.
	c := newTestConverter(t)
	var spawns []spawnReport
	c.SetObserver(spawnObserver{spawns: &spawns})
	call := assistantWith("a1", "msg_1", ts1, toolCall("toolu_wf", "Workflow", `{}`))
	result := toolResultLine("u1", "toolu_wf", ts2, `[{"type":"text","text":"launched"}]`,
		`{"runId":"wf_0001","transcriptDir":"/tmp/wf"}`)

	// Act.
	entries := convertLines(t, c, call, result)

	// Assert.
	if len(entries) != 0 {
		t.Fatalf("entries = %d, want 0 for an exempt tool: keys=%v", len(entries), allKeys(entries))
	}
	if len(spawns) != 1 || spawns[0].TaskID != "wf_0001" || spawns[0].ToolUseID != "toolu_wf" || spawns[0].OutputPath != "/tmp/wf" {
		t.Fatalf("launches reported = %+v, want exactly the workflow's own", spawns)
	}
}
