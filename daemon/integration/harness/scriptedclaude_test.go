package harness

import (
	"os"
	"strings"
	"testing"
)

func TestScriptedClaudeEnvPointsAtAnExecutableScript(t *testing.T) {
	// Act.
	binding := ScriptedClaudeEnv(t, "#!/bin/sh\necho hi\n")

	// Assert.
	path, ok := strings.CutPrefix(binding, "ZETTEL_CLAUDE_BIN=")
	info, err := os.Stat(path)
	if !ok || err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("binding %q: stat %v, want an executable script", binding, err)
	}
	if body, _ := os.ReadFile(path); string(body) != "#!/bin/sh\necho hi\n" {
		t.Fatalf("script = %q, want the one given", body)
	}
}
