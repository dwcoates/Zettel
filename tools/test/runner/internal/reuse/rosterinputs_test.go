package reuse

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/suites"
	"zettel/testrun/internal/testdir"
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
	write(t, f.d.Repo, "src/launcher/AGENTS.md", "prose")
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
		{suite: "home-lib-harness", scripts: []string{"tools/lib/lib-home.sh"},
			moves: []string{"tools/lib/test-lib-home.sh", "tools/lib/lib-home.sh", "src/proto/vocab/home.json"}, stays: "bin/unnamed.sh"},
		{suite: "background-harness", scripts: []string{"tools/test/background.sh"},
			moves: []string{"tools/test/test-background.sh", "tools/test/background.sh"}, stays: "bin/unnamed.sh"},
		{suite: "personal-values-harness", scripts: []string{"tools/lib/lib-harness-report.sh"},
			moves: []string{"tools/lint/test-check-personal-values.sh", "tools/lint/check-personal-values.mjs", "bin/imported.mjs"}, stays: "bin/unnamed.sh"},
		{suite: "requirements-harness", scripts: []string{"tools/install/requirements.sh"},
			moves: []string{"tools/install/test-requirements.sh", "tools/install/requirements.sh", "src/launcher/EmacsStarter/starter.c"}, stays: "bin/unnamed.sh"},
		{suite: "requirements-manifests-harness", scripts: []string{"tools/install/requirements.sh"},
			moves: []string{"tools/install/requirements.sh", "requirements.json", "src/daemon/requirements.json", "docs/user/USER-GUIDE.md", ".githooks/stub",
				"skills/stub", "src/emacs/init/packages.json", "src/emacs/doom/app/zettel/packages.el"}, stays: "bin/unnamed.sh"},
		{suite: "proto",
			moves: []string{"src/proto/Makefile", "src/proto/package-lock.json", "src/proto/src/stub", "src/proto/gen/stub", "src/proto/scripts/generator-id.sh",
				"tools/test/background.sh", "tools/build/swift-store.sh", "tools/lib/lib-home.sh", "tools/lib/lib-bounded.sh",
				"src/launcher/Package.swift", "src/launcher/Package.resolved"}, stays: "bin/unnamed.sh"},
		{suite: "launcher",
			moves: []string{"src/launcher/test.sh", "src/launcher/Package.swift", "src/launcher/Package.resolved", "src/launcher/Sources/stub", "src/launcher/Tests/stub",
				"src/launcher/Bundle/Info.plist", "src/proto/gen/swift/stub", "src/proto/vocab/log-timestamp.json", "src/proto/vocab/home.json"},
			stays: "src/launcher/AGENTS.md"},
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

// TestASmallVitestFilesKeyHoldsNoFileItDoesNotRead reads the keys off the
// checkout itself. From 2026-12-14 to 2026-12-26 every test file of these suites
// was keyed on its whole package, documentation included, while every test over a
// made-up package passed.
func TestASmallVitestFilesKeyHoldsNoFileItDoesNotRead(t *testing.T) {
	const web, shim = "src/webapp/", "src/shim/claude/"
	tests := []struct {
		suite, file string
		// holds are files the test reads, lacks files of the checkout it does not.
		holds, lacks []string
	}{
		{suite: "webapp", file: "test/count-noun.test.ts",
			holds: []string{web + "test/count-noun.test.ts", web + "src/count-noun.ts", web + "test/setup.ts", web + "vitest.config.ts", web + "package.json"},
			lacks: []string{web + "AGENTS.md", web + "test/AGENTS.md", web + "src/format.ts", web + "src/main.ts", web + "test/format.test.ts"}},
		{suite: "webapp-rules", file: "rules/import-cycles.test.ts",
			holds: []string{web + "rules/import-cycles.test.ts", web + "src/main.ts", web + "test/setup.ts", web + "vitest.rules.config.ts"},
			lacks: []string{web + "AGENTS.md", web + "test/AGENTS.md", "src/daemon/AGENTS.md"}},
		{suite: "webapp-webkit", file: "test/webkit/browser-server.webkit.test.ts",
			holds: []string{web + "test/webkit/browser-server.webkit.test.ts", web + "test/webkit/browser-server.ts", web + "vitest.webkit.config.ts"},
			lacks: []string{web + "AGENTS.md", web + "src/styles.css", web + "src/main.ts", web + "test/setup.ts"}},
		{suite: "shim", file: "test/api-usage.test.ts",
			holds: []string{shim + "test/api-usage.test.ts", shim + "src/api-usage.ts", shim + "test/setup.ts", shim + "vitest.config.ts"},
			lacks: []string{shim + "AGENTS.md", shim + "src/main.ts", shim + "test/home.test.ts", "src/shim/lock/main.go",
				"src/shim/vendor-holder/main.go", "src/logging/go/go.mod", "tests/testdata/corpus/MANIFEST.md", "harness/metaprompt/base.md"}},
	}
	repo := testdir.RepoRoot(t)
	for _, tt := range tests {
		t.Run(tt.suite, func(t *testing.T) {
			// Arrange
			s, ok := roster.Lookup(tt.suite)
			if !ok {
				t.Fatalf("the roster holds no suite %s", tt.suite)
			}
			for _, p := range append(slices.Clone(tt.holds), tt.lacks...) {
				if info, err := os.Stat(filepath.Join(repo, p)); err != nil || !info.Mode().IsRegular() {
					t.Fatalf("%s is no file of the checkout (%v), so its absence from a key would say nothing", p, err)
				}
			}
			d := newFixture(t).d
			d.Repo, d.DenyRoots = repo, []string{repo}
			// The runner's own packages, but none of the files the fake makes up
			// for them: the runner's code is not this test's subject.
			d.GoList = func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
				pkgs, err := fakeGoList(dir, tags, tests, patterns...)
				for i := range pkgs {
					pkgs[i].GoFiles = nil
				}
				return pkgs, err
			}
			units := suites.Units{Splits: []suites.Split{{Group: tt.suite + "/one", Items: []string{tt.file}, Chunk: func(id string, _ []string) run.Spec {
				sp := spec(id)
				sp.Argv = append(sp.Argv, "--config", s.UnitConfig())
				return sp
			}}}}

			// Act
			su, err := derive(d, s, units, false)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			key := mustKey(t, repo, unitsByName(su)["one"].MemberSets[tt.file], Facts{Suite: tt.suite})
			for _, p := range tt.holds {
				if _, ok := key.Manifest[p]; !ok {
					t.Errorf("the key does not hold %s", p)
				}
			}
			for _, p := range tt.lacks {
				if _, ok := key.Manifest[p]; ok {
					t.Errorf("the key holds %s, which the file does not read", p)
				}
			}
		})
	}
}

// TestADocumentIsReadByTheUnitsThatNameItAlone holds every declaration of the
// roster to the checkout itself: whatever directory a suite declares, these
// documents are in the contents of no unit's key but those listed.
func TestADocumentIsReadByTheUnitsThatNameItAlone(t *testing.T) {
	tests := []struct {
		doc string
		// readers are the units that name it, "<suite> <unit>".
		readers []string
		// inDirectory is whether another unit declares a directory holding it.
		inDirectory bool
	}{
		{"src/webapp/AGENTS.md", []string{"repo-scans .", "repo-scans checkoutscans"}, false},
		{"src/daemon/AGENTS.md", []string{"repo-scans .", "repo-scans checkoutscans"}, true},
		{"src/services/resources/AGENTS.md", []string{"repo-scans .", "repo-scans agreements", "repo-scans checkoutscans"}, true},
		{"src/sidecar/claude/AGENTS.md", []string{"repo-scans .", "repo-scans checkoutscans"}, true},
	}
	repo := testdir.RepoRoot(t)
	d := Deps{Repo: repo}
	sets := map[string]*confine.InputSet{}
	for _, s := range roster.Suites {
		if s.Reuse == nil {
			continue
		}
		names := keysOf(s.Reuse.Units)
		maps.Copy(names, keysOf(s.Reuse.Markdown))
		names[""] = true
		for name := range names {
			set, err := declaredSet(d, s, name)
			if err != nil {
				t.Fatal(err)
			}
			sets[strings.TrimSpace(s.Name+" "+name)] = set
		}
	}
	for _, tt := range tests {
		t.Run(tt.doc, func(t *testing.T) {
			// Arrange
			if info, err := os.Stat(filepath.Join(repo, tt.doc)); err != nil || !info.Mode().IsRegular() {
				t.Fatalf("%s is no file of the checkout (%v), so its absence from a key would say nothing", tt.doc, err)
			}

			// Act
			var readers []string
			held := 0
			for name, set := range sets {
				if set.Holds(tt.doc) {
					held++
				}
				if set.Contains(tt.doc) {
					readers = append(readers, name)
				}
			}
			slices.Sort(readers)

			// Assert
			if !slices.Equal(readers, tt.readers) {
				t.Errorf("%s is in the contents of the keys of %q, want %q", tt.doc, readers, tt.readers)
			}
			if inDirectory := held > len(readers); inDirectory != tt.inDirectory {
				t.Errorf("another unit's declared directory holds %s = %v, want %v", tt.doc, inDirectory, tt.inDirectory)
			}
		})
	}
}
