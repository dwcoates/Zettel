package harness

import (
	"path/filepath"
	"testing"
)

// ScriptedClaudeEnv writes SCRIPT as a fake `claude` and answers the binding
// that points the daemon's headless calls at it.
func ScriptedClaudeEnv(t testing.TB, script string) string {
	t.Helper()
	claude := filepath.Join(t.TempDir(), "claude")
	writeExecutable(t, claude, script)
	return "ZETTEL_CLAUDE_BIN=" + claude
}
