package reuse

import (
	"path"
	"strings"
	"testing"

	"zettel/testrun/roster"
)

// declaredTree is a checkout holding every file suite s of the real roster
// declares: a stub at each file, one stub in each subtree, and its script,
// which names each of SCRIPTS so the script graph places them.
func declaredTree(t *testing.T, s roster.Suite, scripts ...string) fixture {
	t.Helper()
	f := newFixture(t)
	for _, p := range s.Reuse.Inputs {
		if strings.HasSuffix(p, "/") {
			p += "stub"
		}
		write(t, f.d.Repo, p, "stub")
	}
	body := "#!/usr/bin/env bash\n"
	for _, p := range scripts {
		write(t, f.d.Repo, p, "echo stub")
		body += ". " + path.Base(p) + "\n"
	}
	// There from the start: a key holds the names beside each file it reads.
	write(t, f.d.Repo, "launcher/AGENTS.md", "prose")
	write(t, f.d.Repo, "bin/unnamed.sh", "echo unnamed")
	write(t, f.d.Repo, s.Path, body)
	for _, p := range s.Reuse.Imports {
		write(t, f.d.Repo, p, "import { x } from './imported.mjs';\n")
		write(t, f.d.Repo, path.Join(path.Dir(p), "imported.mjs"), "export const x = 1;\n")
	}
	answer := "a"
	f.d.HostFact = answering(&answer)
	return f
}

// TestAChangeToARealInputMovesTheKeyOfAHarnessThatWasNeverReused holds the
// roster entries of the suites that ran in every gate until 2026-12-23, and of
// the launcher's, to what they read: each row's change moves the key. That
// nothing else is read is the confinement's to prove, whenever the unit runs.
func TestAChangeToARealInputMovesTheKeyOfAHarnessThatWasNeverReused(t *testing.T) {
	tests := []struct {
		suite   string
		scripts []string
		// moves are the paths whose change the key must see, stays one it must
		// not.
		moves []string
		stays string
	}{
		{suite: "home-lib-harness", scripts: []string{"bin/lib-home.sh"},
			moves: []string{"bin/test-lib-home.sh", "bin/lib-home.sh", "proto/vocab/home.json"}, stays: "bin/unnamed.sh"},
		{suite: "background-harness", scripts: []string{"bin/background.sh"},
			moves: []string{"bin/test-background.sh", "bin/background.sh"}, stays: "bin/unnamed.sh"},
		{suite: "personal-values-harness", scripts: []string{"bin/lib-harness-report.sh"},
			moves: []string{"bin/test-check-personal-values.sh", "bin/check-personal-values.mjs", "bin/imported.mjs"}, stays: "bin/unnamed.sh"},
		{suite: "requirements-harness", scripts: []string{"bin/requirements.sh"},
			moves: []string{"bin/test-requirements.sh", "bin/requirements.sh", "launcher/EmacsStarter/starter.c"}, stays: "bin/unnamed.sh"},
		{suite: "requirements-manifests-harness", scripts: []string{"bin/requirements.sh"},
			moves: []string{"bin/requirements.sh", "requirements.json", "daemon/requirements.json", "docs/USER-GUIDE.md", ".githooks/stub",
				"skills/stub", "emacs/packages.json", "doom/app/zettel/packages.el"}, stays: "bin/unnamed.sh"},
		{suite: "proto",
			moves: []string{"proto/Makefile", "proto/package-lock.json", "proto/src/stub", "proto/gen/stub", "proto/scripts/generator-id.sh",
				"bin/background.sh", "bin/swift-store.sh", "bin/lib-home.sh", "bin/lib-bounded.sh",
				"launcher/Package.swift", "launcher/Package.resolved"}, stays: "bin/unnamed.sh"},
		{suite: "launcher",
			moves: []string{"launcher/test.sh", "launcher/Package.swift", "launcher/Package.resolved", "launcher/Sources/stub", "launcher/Tests/stub",
				"launcher/Bundle/Info.plist", "proto/gen/swift/stub", "proto/vocab/log-timestamp.json", "proto/vocab/home.json"},
			stays: "launcher/AGENTS.md"},
	}
	for _, tt := range tests {
		s, ok := roster.Lookup(tt.suite)
		if !ok || s.Reuse == nil {
			t.Errorf("%s is no reusable suite of the roster", tt.suite)
			continue
		}
		key := func(t *testing.T, f fixture) Key {
			t.Helper()
			return f.decide(t, Reusing, s, harnessUnits()).Units[0].Key
		}
		for _, p := range tt.moves {
			t.Run(tt.suite+" moves with "+p, func(t *testing.T) {
				// Arrange
				f := declaredTree(t, s, tt.scripts...)
				before := key(t, f)

				// Act: the change names every script still, so the graph stands.
				body := "changed"
				if p == s.Path || strings.HasSuffix(p, ".mjs") {
					body = "# " + strings.Join(tt.scripts, " ") + " changed\n"
				}
				write(t, f.d.Repo, p, body)

				// Assert
				if key(t, f).Digest == before.Digest {
					t.Fatalf("a change to %s did not move %s's key", p, tt.suite)
				}
			})
		}
		t.Run(tt.suite+" stands on "+tt.stays, func(t *testing.T) {
			// Arrange
			f := declaredTree(t, s, tt.scripts...)
			before := key(t, f)

			// Act
			write(t, f.d.Repo, tt.stays, "changed")

			// Assert
			if after := key(t, f); after.Digest != before.Digest {
				t.Fatalf("a change to %s moved %s's key: %v", tt.stays, tt.suite, after.Manifest.Changed(before.Manifest))
			}
		})
	}
}
