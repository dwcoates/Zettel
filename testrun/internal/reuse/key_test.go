package reuse

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/confine/confinetest"
	"zettel/testrun/internal/suites"
	"zettel/testrun/roster"
)

func mustKey(t *testing.T, repo string, set *confine.InputSet, facts Facts) Key {
	t.Helper()
	k, err := ComputeKey(repo, set, facts)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestTheKeyMovesWithWhatTheSuiteReads(t *testing.T) {
	tests := []struct {
		name  string
		edit  func(t *testing.T, root string)
		facts Facts
		moves bool
	}{
		{name: "a file in a flat directory changed", moves: true,
			edit: func(t *testing.T, root string) { write(t, root, "pkg/a.go", "package pkg // edited") }},
		{name: "a file was added to a flat directory", moves: true,
			edit: func(t *testing.T, root string) { write(t, root, "pkg/b.go", "package pkg") }},
		{name: "a file in a tree changed", moves: true,
			edit: func(t *testing.T, root string) { write(t, root, "prompts/p.md", "new brief") }},
		{name: "a placed file changed", moves: true,
			edit: func(t *testing.T, root string) { write(t, root, "go.mod", "module m2") }},
		{name: "a placed file became executable", moves: true,
			edit: func(t *testing.T, root string) { chmod(t, root, "go.mod", 0o755) }},
		{name: "the toolchain changed", moves: true, facts: Facts{Toolchain: map[string]string{"go": "go1.99"}}},
		{name: "a keyed variable changed", moves: true, facts: Facts{Env: map[string]string{"GOFLAGS": "-race"}}},
		{name: "the roster entry changed", moves: true, facts: Facts{Suite: "other"}},
		{name: "a file outside the set changed", moves: false,
			edit: func(t *testing.T, root string) { write(t, root, "other/x.go", "package other // edited") }},
		{name: "a file in a flat directory's subdirectory changed", moves: false,
			edit: func(t *testing.T, root string) { write(t, root, "pkg/sub/deep.go", "package sub // edited") }},
		{name: "a generated file changed", moves: false,
			edit: func(t *testing.T, root string) { write(t, root, "pkg/gen/out.js", "rebuilt") }},
		{name: "a generated directory vanished from a flat directory", moves: false,
			edit: func(t *testing.T, root string) { removeAll(t, root, "pkg/gen") }},
		{name: "a generated directory appeared in a tree", moves: false,
			edit: func(t *testing.T, root string) { write(t, root, "prompts/cache/c.bin", "cached") }},
		{name: "a directory appeared in a tree", moves: true,
			edit: func(t *testing.T, root string) { write(t, root, "prompts/more/q.md", "brief") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, confinetest.BaseFiles)
			before := mustKey(t, root, confinetest.BaseSet(t), Facts{Suite: "s"})
			facts := Facts{Suite: "s"}
			if tt.facts.Suite != "" {
				facts.Suite = tt.facts.Suite
			}
			facts.Toolchain, facts.Env = tt.facts.Toolchain, tt.facts.Env

			// Act
			if tt.edit != nil {
				tt.edit(t, root)
			}
			after := mustKey(t, root, confinetest.BaseSet(t), facts)

			// Assert
			if moved := after.Digest != before.Digest; moved != tt.moves {
				t.Fatalf("key moved = %v, want %v (changed: %v)", moved, tt.moves, after.Manifest.Changed(before.Manifest))
			}
		})
	}
}

func TestTheSameBytesKeyTheSameInAnyCheckout(t *testing.T) {
	// Arrange
	a, b := confinetest.WriteTree(t, confinetest.BaseFiles), confinetest.WriteTree(t, confinetest.BaseFiles)

	// Act
	ka, kb := mustKey(t, a, confinetest.BaseSet(t), Facts{Suite: "s"}), mustKey(t, b, confinetest.BaseSet(t), Facts{Suite: "s"})

	// Assert
	if ka.Digest != kb.Digest {
		t.Fatalf("two checkouts of the same bytes keyed %s and %s", ka.Short(), kb.Short())
	}
}

func TestAMissingDeclaredInputIsAMissingInputError(t *testing.T) {
	tests := []struct {
		name  string
		place func(*confine.InputSet) error
		want  string
	}{
		{"a file", func(s *confine.InputSet) error { return s.AddFile("metaprompt-gone.md") }, "metaprompt-gone.md"},
		{"a listed directory", func(s *confine.InputSet) error { return s.AddDir("vocab") }, "vocab"},
		{"a flat directory", func(s *confine.InputSet) error { return s.AddFlatDir("pkg") }, "pkg"},
		{"a tree", func(s *confine.InputSet) error { return s.AddTree("prompts") }, "prompts"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, map[string]string{"go.mod": "module m"})
			set := confine.NewInputSet()
			if err := tt.place(set); err != nil {
				t.Fatal(err)
			}

			// Act
			_, err := ComputeKey(root, set, Facts{})

			// Assert
			var missing *MissingInputError
			if !errors.As(err, &missing) || missing.Path != tt.want || !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("err = %v, want a MissingInputError for %s", err, tt.want)
			}
			if !strings.Contains(err.Error(), "the checkout does not hold it") {
				t.Fatalf("err = %q, want it to say the checkout lacks the input", err)
			}
		})
	}
}

func TestAnUnreadableDeclaredInputIsNoMissingInputError(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{"go.mod": "module m"})
	set := confine.NewInputSet()
	if err := set.AddFile("go.mod/child"); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := ComputeKey(root, set, Facts{})

	// Assert
	var missing *MissingInputError
	if err == nil || errors.As(err, &missing) || !strings.Contains(err.Error(), "reuse: input go.mod/child") {
		t.Fatalf("err = %v, want a plain input error, not a MissingInputError", err)
	}
}

func TestAHashedInputInsideAGeneratedTreeIsAnError(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, confinetest.BaseFiles)
	set := confine.NewInputSet()
	for _, err := range []error{set.AddGenerated("pkg"), set.AddFile("pkg/a.go")} {
		if err != nil {
			t.Fatal(err)
		}
	}

	// Act
	_, err := ComputeKey(root, set, Facts{})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "both generated by the run and a hashed input") {
		t.Fatalf("err = %v, want the overlap refused", err)
	}
}

func TestChangedNamesEveryDifferingEntry(t *testing.T) {
	// Arrange
	before := Manifest{"a": "1", "b": "2", "gone": "3"}
	after := Manifest{"a": "1", "b": "9", "new": "4"}

	// Act
	got := after.Changed(before)

	// Assert
	if want := []string{"b", "gone", "new"}; !slices.Equal(got, want) {
		t.Fatalf("Changed = %v, want %v", got, want)
	}
}

func TestAPathOutsideTheCheckoutIsRefused(t *testing.T) {
	for _, p := range []string{"", "../x", "/abs", ".."} {
		t.Run(p, func(t *testing.T) {
			// Act
			err := confine.NewInputSet().AddFile(p)

			// Assert
			if err == nil {
				t.Fatalf("AddFile(%q) was accepted", p)
			}
		})
	}
}

func write(t *testing.T, root, p, body string) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func chmod(t *testing.T, root, p string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(filepath.Join(root, filepath.FromSlash(p)), mode); err != nil {
		t.Fatal(err)
	}
}

// removeAll deletes the repository-relative path rel under root.
func removeAll(t *testing.T, root, rel string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(root, rel)); err != nil {
		t.Fatal(err)
	}
}

// TestTheDigestSpellsEachLineWithItsLengths pins the bytes a key is a hash
// of, which every record in every host's store was made under.
func TestTheDigestSpellsEachLineWithItsLengths(t *testing.T) {
	// Arrange
	m := Manifest{"b/": "dir f:a", "a": "", "@tool go": "go1.24"}
	want := sha256.Sum256([]byte(KeyVersion + "\n8:@tool go=6:go1.24\n1:a=0:\n2:b/=7:dir f:a\n"))

	// Act
	got := m.digest()

	// Assert
	if got != hex.EncodeToString(want[:]) {
		t.Fatalf("digest = %s, want %x", got, want)
	}
}

func TestIsGeneratedNamesEveryPathInAGeneratedSubtree(t *testing.T) {
	h := hasher{generated: []string{"webapp/node_modules", "webapp/.vite-cache"}}
	tests := []struct {
		rel  string
		want bool
	}{
		{"webapp/.vite-cache", true},
		{"webapp/.vite-cache/deps/x.js", true},
		{"webapp/node_modules", true},
		{"webapp/.vite-cache-old", false},
		{"webapp/src/main.ts", false},
		{"webapp", false},
	}
	for _, tt := range tests {
		t.Run(tt.rel, func(t *testing.T) {
			if got := h.isGenerated(tt.rel); got != tt.want {
				t.Fatalf("isGenerated(%q) = %v, want %v", tt.rel, got, tt.want)
			}
		})
	}
}

func TestATextsKeyIsItsOwnAfterTheCacheReadTheFileAsCode(t *testing.T) {
	// Arrange: one unit reads the generated file as code, the next as text.
	root, code := bindingTree(t, "package src\n")
	text := confine.NewInputSet()
	if err := text.AddText("gen/go/x/v1/x.pb.go"); err != nil {
		t.Fatal(err)
	}
	env := KeyEnv{Cache: NewHashCache(), Bindings: mustBindings(t, bindingSet("id"))}
	if _, err := ComputeKeyCached(root, code, Facts{}, env); err != nil {
		t.Fatal(err)
	}

	// Act
	cached, err := ComputeKeyCached(root, text, Facts{}, env)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if alone := bindingKey(t, root, text, env.Bindings); cached.Digest != alone.Digest {
		t.Fatalf("key = %s after the file was read as code, want %s, its key alone", cached.Short(), alone.Short())
	}
}

func TestAKeysManifestIsCompactAndStillSaysWhatChanged(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{"d/a.txt": "one", "d/b.txt": "two"})
	set := confine.NewInputSet()
	if err := set.AddFlatDir("d"); err != nil {
		t.Fatal(err)
	}
	before, err := ComputeKey(root, set, Facts{})
	if err != nil {
		t.Fatal(err)
	}
	write(t, root, "d/b.txt", "three")

	// Act
	after, err := ComputeKey(root, set, Facts{})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range after.Manifest {
		if len(v) != compactValueLen {
			t.Fatalf("%s's value %q is %d long, want %d", name, v, len(v), compactValueLen)
		}
	}
	if got := after.Manifest.Changed(before.Manifest); len(got) != 1 || got[0] != "d/b.txt" {
		t.Fatalf("Changed = %v, want d/b.txt", got)
	}
}

func TestAListingDoesNotHashAConfigsTransientBundle(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{"p/vitest.config.ts": "export default {}"})
	set := confine.NewInputSet()
	if err := set.AddDir("p"); err != nil {
		t.Fatal(err)
	}
	before, err := ComputeKey(root, set, Facts{})
	if err != nil {
		t.Fatal(err)
	}
	write(t, root, "p/vitest.config.ts.timestamp-1794416560305-e10a16afab32.mjs", "bundled")

	// Act
	after, err := ComputeKey(root, set, Facts{})

	// Assert
	if err != nil || after.Digest != before.Digest {
		t.Fatalf("keys %s %s (%v), want a bundle appearing to move nothing", before.Short(), after.Short(), err)
	}
}

func TestAnIgnoredPathMovesNoTreesKey(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, root string)
	}{
		{name: "a file under an ignored directory changes", change: func(t *testing.T, root string) {
			write(t, root, "prompts/session/emacs.log", "a later session")
		}},
		{name: "an ignored file appears", change: func(t *testing.T, root string) {
			write(t, root, "prompts/binary", "rebuilt")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, map[string]string{"prompts/p.md": "brief", "prompts/session/emacs.log": "one session"})
			set := confine.NewInputSet()
			if err := set.AddTree("prompts"); err != nil {
				t.Fatal(err)
			}
			ignored := Ignored{"prompts/session/", "prompts/binary"}
			before, err := ComputeKeyCached(root, set, Facts{}, KeyEnv{Ignored: ignored})
			if err != nil {
				t.Fatal(err)
			}

			// Act
			tt.change(t, root)
			after, err := ComputeKeyCached(root, set, Facts{}, KeyEnv{Ignored: ignored})

			// Assert
			if err != nil || after.Digest != before.Digest {
				t.Fatalf("keys %s %s (%v), want an ignored path to move nothing", before.Short(), after.Short(), err)
			}
		})
	}
}

func TestGitsOwnFilesMoveNoKeyOfTheWholeCheckout(t *testing.T) {
	tests := []struct {
		name string
		at   string
	}{
		{name: "a main checkout's directory", at: ".git/index.lock"},
		{name: "a linked worktree's pointer file", at: ".git"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, map[string]string{"a.go": "package a"})
			set := confine.NewInputSet()
			if err := set.AddTree("."); err != nil {
				t.Fatal(err)
			}
			env := KeyEnv{Ignored: parseIgnored("")}
			before, err := ComputeKeyCached(root, set, Facts{}, env)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			write(t, root, tt.at, "written while the run plans")
			after, err := ComputeKeyCached(root, set, Facts{}, env)

			// Assert
			if err != nil || after.Digest != before.Digest {
				t.Fatalf("keys %s %s (%v), want git's own files to move nothing", before.Short(), after.Short(), err)
			}
		})
	}
}

func TestATrackedFileBesideAnIgnoredOneStillMovesTheKey(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{"prompts/p.md": "brief", "prompts/session/emacs.log": "one session"})
	set := confine.NewInputSet()
	if err := set.AddTree("prompts"); err != nil {
		t.Fatal(err)
	}
	ignored := Ignored{"prompts/session/"}
	before, err := ComputeKeyCached(root, set, Facts{}, KeyEnv{Ignored: ignored})
	if err != nil {
		t.Fatal(err)
	}

	// Act
	write(t, root, "prompts/p.md", "a new brief")
	after, err := ComputeKeyCached(root, set, Facts{}, KeyEnv{Ignored: ignored})

	// Assert
	if err != nil || after.Digest == before.Digest {
		t.Fatalf("keys %s %s (%v), want the tracked change to move the key", before.Short(), after.Short(), err)
	}
}

func TestParseIgnoredReadsEveryNULSeparatedPathBesideGitsOwnDirectory(t *testing.T) {
	// Act
	got := parseIgnored(".claude/emacs/\x00webapp/dist/\x00daemon/cmd/zettel/zettel\x00")

	// Assert
	want := Ignored{".git/", ".claude/emacs/", "webapp/dist/", "daemon/cmd/zettel/zettel"}
	if len(got) != len(want) {
		t.Fatalf("parseIgnored = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("parseIgnored = %v, want %v", got, want)
		}
	}
}

func TestFailsItsSuiteAlone(t *testing.T) {
	cause := errors.New("the cause")
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "an input the checkout lacks", err: &MissingInputError{Path: "p", Err: cause}, want: true},
		{name: "a host fact that cannot be read", err: &HostFactError{Suite: "s", Fact: "f", Err: cause}, want: true},
		{name: "generated code that cannot be read", err: &UnreadableBindingError{Path: "p", Err: cause}, want: true},
		{name: "one of them wrapped", err: fmt.Errorf("reuse: key s@u: %w", &MissingInputError{Path: "p", Err: cause}), want: true},
		{name: "the runner's own failure", err: cause},
		{name: "no error", err: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := FailsItsSuiteAlone(tt.err)

			// Assert
			if got != tt.want {
				t.Fatalf("FailsItsSuiteAlone(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// A file a unit is refused moves its key by what the unit may still see of it:
// its name in a listing, and whether it is executable.
func TestAnUnreadFileMovesTheKeyByItsNameAndItsExecutableBit(t *testing.T) {
	tests := []struct {
		name  string
		path  string
		exec  bool
		moves bool
	}{
		{"its contents", "prompts/p.md", false, false},
		{"its executable bit", "prompts/p.md", true, true},
		{"one added", "prompts/new.md", false, true},
		{"another file's contents", "prompts/run.sh", false, true},
		{"one placed in a flat directory", "pkg/notes.md", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, confinetest.BaseFiles)
			write(t, root, "prompts/run.sh", "echo")
			write(t, root, "pkg/notes.md", "notes")
			set := confinetest.BaseSet(t)
			if err := set.AddUnread(".md"); err != nil {
				t.Fatal(err)
			}
			before := mustKey(t, root, set, Facts{})

			// Act
			write(t, root, tt.path, "edited")
			if tt.exec {
				chmod(t, root, tt.path, 0o755)
			}
			after := mustKey(t, root, set, Facts{})

			// Assert
			if moved := before.Digest != after.Digest; moved != tt.moves {
				t.Fatalf("moved = %v, want %v: %v", moved, tt.moves, after.Manifest.Changed(before.Manifest))
			}
		})
	}
}

// Units of one run share the parts of their keys, and one that reads a subtree
// whole must not take the part of one that leaves files of it unread.
func TestAPhasesCacheKeepsAnUnreadSubtreeApart(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, confinetest.BaseFiles)
	whole, partly := confinetest.BaseSet(t), confinetest.BaseSet(t)
	if err := partly.AddUnread(".md"); err != nil {
		t.Fatal(err)
	}
	cache := NewHashCache()
	key := func(set *confine.InputSet) Manifest {
		k, err := ComputeKeyCached(root, set, Facts{}, KeyEnv{Cache: cache})
		if err != nil {
			t.Fatal(err)
		}
		return k.Manifest
	}

	// Act
	first, second := key(partly), key(whole)

	// Assert
	if first["prompts/p.md"] == second["prompts/p.md"] {
		t.Errorf("both units' keys hold %q for prompts/p.md, which one of them may not read", first["prompts/p.md"])
	}
}

func TestWhatASuiteLeavesUnreadIsPartOfItsUnitsKey(t *testing.T) {
	// Arrange
	with, without := roster.Suite{Name: "s", Reuse: &roster.Reuse{Unread: []string{".md"}}}, roster.Suite{Name: "s", Reuse: &roster.Reuse{}}

	// Act
	a, b := unitDesc(with, "", suites.Invocation{}), unitDesc(without, "", suites.Invocation{})

	// Assert
	if a == b || !strings.Contains(a, `unread=[".md"]`) {
		t.Fatalf("the units are %q and %q, want the first to name what it leaves unread", a, b)
	}
}

func TestADeclaredUnreadSuffixReachesTheSuitesSet(t *testing.T) {
	tests := []struct {
		name, suffix, wantErr string
	}{
		{"a suffix", ".md", ""},
		{"no suffix", "md", "no file name suffix"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			set := confine.NewInputSet()

			// Act
			err := addDeclared(f.d, set, roster.Script, &roster.Reuse{Unread: []string{tt.suffix}})

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !slices.Equal(set.Unread(), []string{tt.suffix}) {
				t.Fatalf("unread = %q, %v; want %q", set.Unread(), err, tt.suffix)
			}
		})
	}
}

// What a unit was shown to be missing is refused once it is there, so its pass
// says nothing of the checkout that holds it.
func TestAPathKnownToBeAbsentMovesTheKeyOnceItIsThere(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, confinetest.BaseFiles)
	with, without := confinetest.BaseSet(t), confinetest.BaseSet(t)
	if err := with.AddAbsent("other/node_modules"); err != nil {
		t.Fatal(err)
	}
	none := mustKey(t, root, without, Facts{}).Digest
	missing := mustKey(t, root, with, Facts{}).Digest

	// Act
	write(t, root, "other/node_modules/dep.js", "x")
	there := mustKey(t, root, with, Facts{}).Digest

	// Assert
	if missing == none {
		t.Error("the key does not hold that a path was seen to be missing")
	}
	if there == missing {
		t.Error("what appeared where nothing was left the key as it was")
	}
	if got := mustKey(t, root, without, Facts{}).Digest; got != none {
		t.Error("what appeared moved the key of a unit that may not look there")
	}
}
