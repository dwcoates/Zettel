// Package layouttest lays a checkout's layout file into a test's fixture.
package layouttest

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"zettel/shared/layout"
)

// Entries are a layout file's two groups.
type Entries struct {
	Sources   map[string]string `json:"sources"`
	Artifacts map[string]string `json:"artifacts"`
}

// Standard are the entries of the repository's own .zettel/layout.json
// (layouttest_test.go holds the two equal).
func Standard() Entries {
	return Entries{
		Sources: map[string]string{
			"vocab": "src/proto/vocab", "prompts": "harness/prompts", "metaprompt": "harness/metaprompt/base.md",
			"metaprompt_lead": "harness/metaprompt/lead.md", "metaprompt_merge_queue": "harness/metaprompt/merge-queue.md",
			"metaprompt_queue_bypass": "harness/metaprompt/queue-bypass.md", "elisp": "src/emacs/lisp", "emacs_init": "src/emacs/init",
			"doom": "src/emacs/doom", "images": "assets", "tldr_grammar": "src/tree-sitter-tldr/tldr_prompt/src",
			"commit_hook": "src/emacs/prepare-commit-msg-emoji.sh", "build_script": "tools/build/build-frontend.sh",
			"requirements_script": "tools/install/requirements.sh", "requirements_manifest": "requirements.json",
			"wifi_helper_build": "src/services/wifi/helper/build.sh", "land_direct_script": "tools/deploy/land-direct.sh",
			"logs_script": "bin/logs.sh", "push_release_script": "tools/deploy/push-release.sh",
			"byte_compile_script": "tools/lint/byte-compile.sh", "readiness_script": "tools/diagnose/readiness-report.sh",
			"contract_check_script": "tools/deploy/daemon-contract-current.sh",
			"bounce_script":         "tools/deploy/bounce-zettel-forcefully.sh", "shim_doctor_script": "tools/diagnose/agent-shim-doctor.sh",
		},
		Artifacts: map[string]string{
			"daemon": "src/daemon/bin/zettel", "shim": "src/shim/claude/dist/main.js", "webapp": "src/webapp/dist",
		},
	}
}

// Moved is Standard with every entry under a directory of its own, the layout
// a landing that moves everything would write.
func Moved() Entries {
	e := Standard()
	for _, group := range []map[string]string{e.Sources, e.Artifacts} {
		for name, at := range group {
			group[name] = "moved/" + at
		}
	}
	return e
}

// Write writes the standard layout into root.
func Write(t testing.TB, root string) { WriteEntries(t, root, Standard()) }

// WriteWith writes the standard layout into root with the sources named
// overridden.
func WriteWith(t testing.TB, root string, sources map[string]string) {
	e := Standard()
	maps.Copy(e.Sources, sources)
	WriteEntries(t, root, e)
}

// WriteEntries writes e as root's layout file.
func WriteEntries(t testing.TB, root string, e Entries) {
	t.Helper()
	body, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("layouttest: encode the layout: %v", err)
	}
	file := filepath.Join(root, filepath.FromSlash(layout.File))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatalf("layouttest: make %s: %v", filepath.Dir(file), err)
	}
	if err := os.WriteFile(file, body, 0o644); err != nil {
		t.Fatalf("layouttest: write %s: %v", file, err)
	}
}
