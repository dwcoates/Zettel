package reuse

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/roster"
)

// graphSuite is a script suite whose scripts come from bin/.
var graphSuite = roster.Suite{Name: "graph", Kind: roster.Script, Path: "bin/test-g.sh", Reuse: &roster.Reuse{Scripts: []string{"bin/"}}}

// graphFixture writes bin/ scripts into the fixture: test-g.sh sources
// lib-a.sh, which runs helper.sh; other.sh is named by nobody.
func graphFixture(t *testing.T) fixture {
	t.Helper()
	f := newFixture(t)
	bin := filepath.Join(f.d.Repo, "bin")
	for name, body := range map[string]string{
		"test-g.sh": `. "$(dirname "$0")/lib-a.sh"`,
		"lib-a.sh":  `"$BIN/helper.sh" --go`,
		"helper.sh": "echo hi",
		"other.sh":  "echo unrelated",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func TestAScriptGraphPlacesEveryScriptItsScriptsName(t *testing.T) {
	// Arrange
	f := graphFixture(t)

	// Act
	set, err := SuiteInputs(f.d, graphSuite)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/bin/test-g.sh", "/bin/lib-a.sh", "/bin/helper.sh"} {
		if !set.Contains(strings.TrimPrefix(p, "/")) {
			t.Errorf("the envelope does not place %s", p)
		}
	}
	if set.Contains("bin/other.sh") {
		t.Error("the envelope places a script no placed script names")
	}
}

// tools/test/test-wifi-helper.sh runs src/services/wifi/helper/build.sh, which the roster declares
// and which sources tools/lib/lib-home.sh (2026-12-24).
func TestAScriptGraphFollowsTheShellScriptsTheSuiteDeclares(t *testing.T) {
	const sourcing = `. "$here/../bin/other.sh"`
	tests := []struct {
		name, file, body string
		inputs           []string
		want             bool
	}{
		{name: "a script in a declared subtree", file: "tool/build.sh", body: sourcing, inputs: []string{"tool/"}, want: true},
		{name: "a declared script", file: "tool/build.sh", body: sourcing, inputs: []string{"tool/build.sh"}, want: true},
		{name: "a declared script with no extension", file: "tool/build", body: "#!/usr/bin/env bash\n" + sourcing, inputs: []string{"tool/"}, want: true},
		{name: "a declared file that is no script", file: "tool/README.md", body: sourcing, inputs: []string{"tool/"}},
		{name: "a declared file with no extension that is no script", file: "tool/LICENSE", body: "See " + sourcing, inputs: []string{"tool/"}},
		{name: "a script git ignores", file: "tool/out/build.sh", body: sourcing, inputs: []string{"tool/"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := graphFixture(t)
			f.d.Ignored = Ignored{"tool/out/"}
			write(t, f.d.Repo, tt.file, tt.body)
			s := graphSuite
			s.Reuse = &roster.Reuse{Scripts: []string{"bin/"}, Inputs: tt.inputs}

			// Act
			set, err := SuiteInputs(f.d, s)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := set.Contains("bin/other.sh"); got != tt.want {
				t.Fatalf("the script it sources is placed = %v, want %v", got, tt.want)
			}
		})
	}
}

// Until 2026-12-26 a harness whose text said "AGENTS.md" was keyed on each document
// of that name in its script directories.
func TestAScriptGraphPlacesNoDocumentAScriptNames(t *testing.T) {
	// Arrange
	f := graphFixture(t)
	write(t, f.d.Repo, "bin/NOTES.md", "prose")
	write(t, f.d.Repo, "bin/lib-a.sh", `cat "$BIN/NOTES.md"; "$BIN/helper.sh"`)

	// Act
	set, err := SuiteInputs(f.d, graphSuite)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if set.Holds("bin/NOTES.md") || !set.Contains("bin/helper.sh") {
		t.Fatalf("placed %v, want the script the library names and not the document", set.Files())
	}
}

// The placement check derives every suite, so an input one of them lacks fails
// that suite where it is keyed, never the whole run where it is derived.
func TestAScriptSuitesMissingInputFailsItsKeyAndNotItsDerivation(t *testing.T) {
	// Arrange
	f := graphFixture(t)
	s := graphSuite
	s.Reuse = &roster.Reuse{Scripts: []string{"bin/"}, Inputs: []string{"gone/"}}

	// Act
	set, err := SuiteInputs(f.d, s)
	if err != nil {
		t.Fatalf("SuiteInputs = %v, want the suite derived", err)
	}
	_, err = ComputeKey(f.d.Repo, set, Facts{})

	// Assert
	var missing *MissingInputError
	if !errors.As(err, &missing) || missing.Path != "gone" || !FailsItsSuiteAlone(err) {
		t.Fatalf("err = %v, want a MissingInputError for gone, which fails its suite alone", err)
	}
}

func TestAScriptSuiteWithNoScriptOrDirectoryFailsAlone(t *testing.T) {
	tests := []struct {
		name   string
		change func(s *roster.Suite)
		want   string
	}{
		{name: "its script is gone", change: func(s *roster.Suite) { s.Path = "bin/gone.sh" }, want: "bin/gone.sh"},
		{name: "a directory of its scripts is gone", change: func(s *roster.Suite) { s.Reuse = &roster.Reuse{Scripts: []string{"gone/"}} }, want: "gone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := graphFixture(t)
			s := graphSuite
			tt.change(&s)

			// Act
			_, err := SuiteInputs(f.d, s)

			// Assert
			var missing *MissingInputError
			if !errors.As(err, &missing) || missing.Path != tt.want {
				t.Fatalf("err = %v, want a MissingInputError for %s", err, tt.want)
			}
		})
	}
}

func TestAScriptGraphPlacesItsDirectorysListing(t *testing.T) {
	// Arrange
	f := graphFixture(t)

	// Act
	set, err := SuiteInputs(f.d, graphSuite)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range set.Dirs() {
		if d == "bin" {
			found = true
		}
	}
	if !found {
		t.Fatalf("listings %v, want bin's listing placed so a glob over it sees every name", set.Dirs())
	}
}

func TestAChangeToAScriptNoPlacedScriptNamesMovesNoKey(t *testing.T) {
	// Arrange
	f := graphFixture(t)
	set, err := SuiteInputs(f.d, graphSuite)
	if err != nil {
		t.Fatal(err)
	}
	before := mustKey(t, f.d.Repo, set, Facts{})

	// Act
	if err := os.WriteFile(filepath.Join(f.d.Repo, "bin", "other.sh"), []byte("echo changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	after := mustKey(t, f.d.Repo, set, Facts{})

	// Assert
	if after.Digest != before.Digest {
		t.Fatal("a change to a script the suite never names moved its key")
	}
}

func TestAScriptGraphLeavesOutWhatGitIgnores(t *testing.T) {
	// Arrange: lib-a.sh names a binary a build leaves in bin/.
	f := graphFixture(t)
	if err := os.WriteFile(filepath.Join(f.d.Repo, "bin", "lib-a.sh"), []byte(`"$BIN/helper.sh"; "$BIN/built-tool"`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.d.Repo, "bin", "built-tool"), []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.d.Ignored = Ignored{"bin/built-tool"}

	// Act
	set, err := SuiteInputs(f.d, graphSuite)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if set.Contains("bin/built-tool") {
		t.Fatal("the envelope places a file git ignores")
	}
}

func TestAScriptGraphNamesNoLinkToADirectory(t *testing.T) {
	// Arrange: bin/skill links to a directory, and the script names it.
	f := graphFixture(t)
	if err := os.MkdirAll(filepath.Join(f.d.Repo, "prompts", "skill"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.d.Repo, "prompts", "skill"), filepath.Join(f.d.Repo, "bin", "skill")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.d.Repo, "bin", "test-g.sh"), []byte(`. "$(dirname "$0")/lib-a.sh"; ls skill`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	set, err := SuiteInputs(f.d, graphSuite)

	// Assert
	if err != nil {
		t.Fatalf("SuiteInputs: %v, want a link to a directory left out of the graph", err)
	}
	if set.Contains("bin/skill") {
		t.Fatal("the envelope places a link to a directory as a script")
	}
}

func TestNamesOfAScript(t *testing.T) {
	tests := []struct {
		name string
		path string
		src  string
		want []string
	}{
		{"a script sourced beside it", "bin/x.sh", `. "$THIS_DIR/lib-a.sh"`, []string{"lib-a.sh"}},
		{"a script in a list, reached through a variable", "bin/x.sh", "for s in lib-a.sh lib-b.sh; do . \"$BIN/$s\"; done", []string{"lib-a.sh", "lib-b.sh"}},
		{"a longer name is not the shorter one in it", "bin/x.sh", "bin/test-lib-a.sh bin/lib-a.sh.bak", []string{"lib-a.sh.bak", "test-lib-a.sh"}},
		{"a name ended by an escaped line break", "bin/x.sh", `printf 'lib-a.sh\nlib-b.sh\tc.sh\n'`, []string{"c.sh", "lib-a.sh", "lib-b.sh"}},
		{"a whole-line comment", "bin/x.sh", "  # see bin/lib-a.sh\n. bin/lib-b.sh # and bin/lib-c.sh", []string{"lib-b.sh", "lib-c.sh"}},
		{"a Go comment", "bin/x.go", "// lib-a.sh reads this\nvar p = \"lib-b.sh\"\n# lib-c.sh", []string{"lib-b.sh", "lib-c.sh"}},
		{"an Emacs Lisp comment", "bin/x.el", ";; lib-a.sh\n(load \"b.el\")", []string{"b.el"}},
		{"a data file has no comments", "bin/x.md", "# lib-a.sh", []string{"lib-a.sh"}},
		{"a message to the error stream", "bin/x.sh", `[ -x "$B" ] || { echo "no \"$B\"; run bin/lib-a.sh $x" >&2; exit 1; }`, nil},
		{"a formatted message to the error stream", "bin/x.sh", `printf "run bin/lib-a.sh %s" >&2`, nil},
		{"a message that runs a script", "bin/x.sh", `echo "got $(bin/lib-a.sh)" >&2`, []string{"lib-a.sh"}},
		{"a script whose own output goes to the error stream", "bin/x.sh", `echo "a"; bin/lib-a.sh "b" >&2`, []string{"lib-a.sh"}},
		{"a message to the output stream", "bin/x.sh", `echo "bin/lib-a.sh"`, []string{"lib-a.sh"}},
		{"a plain word as prose", "bin/x.sh", `say "zettel is up"`, nil},
		{"a plain word as the last of a path", "bin/x.sh", `"$BIN/zettel" up`, []string{"zettel"}},
		{"a plain word quoted after the slash", "bin/x.sh", `"$BIN"/"zettel"`, []string{"zettel"}},
		{"a plain word joined to a path in Python", "bin/x.py", `BIN / "zettel"`, []string{"zettel"}},
		{"a variable after the slash", "bin/x.sh", `"$BIN/$zettel"`, nil},
		{"a hook named by its bare name", "bin/x.sh", "two_commit_repo \"$TMP\" pre-push", []string{"pre-push"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := namesOf(tt.path, tt.src)

			// Assert: every name wanted, and no other that could be a script's.
			var scripts []string
			for _, n := range got {
				if n == "zettel" || n == "pre-push" || strings.Contains(strings.Trim(n, "."), ".") {
					scripts = append(scripts, n)
				}
			}
			if !slices.Equal(scripts, tt.want) {
				t.Fatalf("namesOf = %q, want %q", scripts, tt.want)
			}
		})
	}
}

func TestAChangeToAScriptReachedByNameMovesTheKeyAndAMentionDoesNot(t *testing.T) {
	tests := []struct {
		name  string
		body  string
		moves bool
	}{
		{"run through its path", `"$BIN/other.sh"`, true},
		{"mentioned in a comment", "# other.sh does the rest", false},
		{"mentioned in an error message", `echo "run bin/other.sh first" >&2`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: helper.sh, two steps from the suite's script, holds body.
			f := graphFixture(t)
			write(t, f.d.Repo, "bin/helper.sh", tt.body)
			key := func() Key {
				set, err := SuiteInputs(f.d, graphSuite)
				if err != nil {
					t.Fatal(err)
				}
				return mustKey(t, f.d.Repo, set, Facts{})
			}
			before := key()

			// Act
			write(t, f.d.Repo, "bin/other.sh", "echo changed")

			// Assert
			if moved := key().Digest != before.Digest; moved != tt.moves {
				t.Fatalf("a change to other.sh moved the key: %v, want %v", moved, tt.moves)
			}
		})
	}
}

// The runner and the tests service are Go modules standing beside the test
// scripts of tools/, so a script directory's walk leaves a module out.
func TestAScriptGraphLeavesOutAGoModuleOfItsDirectory(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  bool
	}{
		{name: "a plain directory", files: map[string]string{"bin/sub/x.sh": ""}, want: true},
		{name: "a module", files: map[string]string{"bin/sub/x.sh": "", "bin/sub/go.mod": "module sub\n"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := graphFixture(t)
			for file, body := range tt.files {
				write(t, f.d.Repo, file, body)
			}
			write(t, f.d.Repo, "bin/helper.sh", `"$BIN/x.sh"`)

			// Act
			set, err := SuiteInputs(f.d, graphSuite)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if placed, listed := set.Contains("bin/sub/x.sh"), slices.Contains(set.Dirs(), "bin/sub"); placed != tt.want || listed != tt.want {
				t.Fatalf("the script placed = %v, the directory listed = %v, want %v", placed, listed, tt.want)
			}
		})
	}
}

func TestAScriptGraphFailsOnADirectoryItCannotLookIn(t *testing.T) {
	// Arrange: a directory whose go.mod cannot even be asked for.
	f := graphFixture(t)
	write(t, f.d.Repo, "bin/sub/x.sh", "")
	sub := filepath.Join(f.d.Repo, "bin", "sub")
	if err := os.Chmod(sub, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(sub, 0o755); err != nil {
			t.Error(err)
		}
	})

	// Act
	_, err := SuiteInputs(f.d, graphSuite)

	// Assert
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "bin/sub") {
		t.Fatalf("err = %v, want the refusal naming bin/sub", err)
	}
}
