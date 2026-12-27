package merge

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/lifecycleconfig"
)

func TestRunKeptScriptRunsTheScriptFromTheRepositoryBoundedByItsTimeout(t *testing.T) {
	// Arrange
	h := newHarness(t)
	script := lifecycleconfig.ScriptHook("bin/x.sh", 7).GetScript()

	// Act
	RunKeptScript(context.Background(), h.hooks, h.repoRoot, script, []string{"A=b"}, filepath.Join(t.TempDir(), "x.log"))

	// Assert
	runs := h.hooks.ran()
	want := hookRun{dir: h.repoRoot, argv: []string{"bash", filepath.Join(h.repoRoot, "bin/x.sh")}, env: []string{"A=b"}, timeout: 7 * time.Second, grace: keptScriptGrace}
	if len(runs) != 1 || runs[0].dir != want.dir || !slices.Equal(runs[0].argv, want.argv) || !slices.Equal(runs[0].env, want.env) || runs[0].timeout != want.timeout || runs[0].grace != want.grace {
		t.Fatalf("runs = %+v, want one %+v", runs, want)
	}
}

func TestRunKeptScriptHandsItsArgumentsToTheScript(t *testing.T) {
	// Arrange
	h := newHarness(t)
	script := lifecycleconfig.ScriptHook("bin/land.sh", 5).GetScript()

	// Act
	RunKeptScript(context.Background(), h.hooks, h.repoRoot, script, nil, filepath.Join(t.TempDir(), "x.log"), "/repo", "patch", "the line", "branch")

	// Assert
	runs := h.hooks.ran()
	want := []string{"bash", filepath.Join(h.repoRoot, "bin/land.sh"), "/repo", "patch", "the line", "branch"}
	if len(runs) != 1 || !slices.Equal(runs[0].argv, want) {
		t.Fatalf("runs = %+v, want one running %v", runs, want)
	}
}

func TestRunKeptScriptKeepsTheScriptsWholeOutput(t *testing.T) {
	// Arrange
	h := newHarness(t)
	script := lifecycleconfig.ScriptHook("bin/x.sh", 7).GetScript()
	h.hooks.outputs[filepath.Join(h.repoRoot, "bin/x.sh")] = "one\ntwo\n"
	path := filepath.Join(t.TempDir(), "x.log")

	// Act
	ran := RunKeptScript(context.Background(), h.hooks, h.repoRoot, script, nil, path)

	// Assert
	body, err := os.ReadFile(path)
	if ran.LogErr != nil || err != nil || string(body) != "one\ntwo\n" {
		t.Fatalf("log = %q, %v (log error %v), want the script's whole output", body, err, ran.LogErr)
	}
}

func TestRunKeptScriptReportsALogThatCannotBeWritten(t *testing.T) {
	// Arrange: the log's directory is a file.
	h := newHarness(t)
	script := lifecycleconfig.ScriptHook("bin/x.sh", 7).GetScript()
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	ran := RunKeptScript(context.Background(), h.hooks, h.repoRoot, script, nil, filepath.Join(blocker, "x.log"))

	// Assert
	if ran.LogErr == nil || ran.Err != nil || ran.Failure(script) != "" {
		t.Fatalf("run = %+v, want a script that ran and a log error", ran)
	}
}
