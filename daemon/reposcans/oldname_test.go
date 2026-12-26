package reposcans

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// oldProductName matches every spelling of the name the product had before
// it was Zettel. It is assembled from its halves so that this file does not
// itself spell the name it forbids.
var oldProductName = regexp.MustCompile(`(?i)agent` + `[-_ ]?` + `repl`)

// oldNameExempt is the one tree that may spell the old name: the rename's own
// transform, whose rules and tests state what it renames.
const oldNameExempt = "scripts/rename/"

// oldNameExemptFile and oldNameExemptLine are the one line of the module that
// may spell the old name: the constant the daemon knows the log files minted
// under it by. The line is exempt only as written here and only in that file,
// and the gate fails once it is gone, so the exemption cannot outlive it.
const oldNameExemptFile = "daemon/internal/dlog/logname.go"

var oldNameExemptLine = `const formerLogPrefix = "agent` + `-repl-"`

// oldNameSkippedDirs are directories that hold no source of the module's
// own: fetched packages and build output.
var oldNameSkippedDirs = map[string]bool{
	"node_modules": true, ".git": true, ".build": true, ".typecheck-cache": true, ".lint-cache": true, ".vite-cache": true, "dist": true,
}

// binaryExtensions names the files whose bytes are not text. Only these may
// hold a NUL byte: every other file is source, whatever its extension, so a
// kind of source nobody listed is scanned rather than skipped.
var binaryExtensions = map[string]bool{
	".bin": true, ".gif": true, ".gz": true, ".icns": true, ".ico": true, ".jpeg": true, ".jpg": true,
	".otf": true, ".pdf": true, ".png": true, ".ttf": true, ".webp": true, ".woff": true, ".woff2": true, ".zip": true,
}

// holdsOldName reports whether oldProductName matches anywhere in src, without
// running the pattern: it finds each "repl" in either case and reads what
// stands before it. The pattern alone over every line of the repository cost
// 1.9 CPU-seconds, and this scan runs at nearly every landing (2026-12-23).
func holdsOldName(src []byte) bool {
	const head, tail = "agent", "repl"
	lower := bytes.ToLower(src)
	for from := 0; ; {
		at := bytes.Index(lower[from:], []byte(tail))
		if at < 0 {
			return false
		}
		before := lower[:from+at]
		if n := len(before); n > 0 && (before[n-1] == '-' || before[n-1] == '_' || before[n-1] == ' ') {
			if bytes.HasSuffix(before[:n-1], []byte(head)) {
				return true
			}
		}
		if bytes.HasSuffix(before, []byte(head)) {
			return true
		}
		from += at + len(tail)
	}
}

// oldNameSites answers every place under root that still spells the old
// product name, sorted: `path` for a file or directory named with it, and
// `path:line` for a line of text holding it. A binary file's bytes are not
// text and are not read as such, but its name is still judged.
//
// rawNULs is every line of a source file holding a raw NUL byte, as
// `path:line`. Tools that take a NUL for the mark of a binary (grep, git's
// diff) skip such a file, so its source writes the byte as an escape instead.
func oldNameSites(root string) (sites, rawNULs []string, err error) {
	err = repofiles.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if oldNameSkippedDirs[d.Name()] || rel+"/" == oldNameExempt {
				return filepath.SkipDir
			}
		}
		if rel != "." && oldProductName.MatchString(d.Name()) {
			sites = append(sites, rel)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if binaryExtensions[strings.ToLower(filepath.Ext(rel))] {
			return nil
		}
		src, err := repofiles.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.IndexByte(src, 0) < 0 && !holdsOldName(src) {
			return nil
		}
		for i, line := range strings.Split(string(src), "\n") {
			if oldProductName.MatchString(line) && !(rel == oldNameExemptFile && line == oldNameExemptLine) {
				sites = append(sites, rel+":"+strconv.Itoa(i+1))
			}
			if strings.ContainsRune(line, 0) {
				rawNULs = append(rawNULs, rel+":"+strconv.Itoa(i+1))
			}
		}
		return nil
	})
	slices.Sort(sites)
	slices.Sort(rawNULs)
	return sites, rawNULs, err
}

// TestNothingSpellsTheOldProductName is the rename's gate: no file of the
// module, and no file's or directory's name, spells the name the product had
// before it was Zettel, so a branch cut before the rename cannot bring it
// back by merging. No source file holds a raw NUL byte either, which would
// hide it from every tool that takes it for a binary.
func TestNothingSpellsTheOldProductName(t *testing.T) {
	// Arrange.
	root := sourcescan.RepoRoot(t)

	// Act.
	sites, rawNULs, err := oldNameSites(root)

	// Assert.
	if err != nil {
		t.Fatalf("scan the module for the old product name: %v", err)
	}
	if len(rawNULs) > 0 {
		t.Errorf("%d source lines hold a raw NUL byte (write it as an escape such as \\u0000, or add a real binary's extension to binaryExtensions):\n  %s",
			len(rawNULs), strings.Join(rawNULs, "\n  "))
	}
	exempted, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(oldNameExemptFile)))
	if err != nil {
		t.Fatalf("read the file holding the exempt line: %v", err)
	}
	if n := strings.Count(string(exempted), "\n"+oldNameExemptLine+"\n"); n != 1 {
		t.Errorf("%s holds the exempt line %d times, want once; when the constant goes, drop oldNameExemptFile and oldNameExemptLine", oldNameExemptFile, n)
	}
	if len(sites) > 0 {
		shown := sites
		if len(shown) > 20 {
			shown = shown[:20]
		}
		t.Fatalf("%d places still spell the old product name (apply scripts/rename/rename.mjs to the branch); the first are:\n  %s",
			len(sites), strings.Join(shown, "\n  "))
	}
}

func TestOldNameSites(t *testing.T) {
	old := "agent" + "-repl"
	tests := []struct {
		name     string
		files    map[string]string
		want     []string
		wantNULs []string
	}{
		{name: "a clean tree", files: map[string]string{"a.go": "package a\n"}, want: nil},
		{name: "a line of text", files: map[string]string{"a.go": "package a\n// " + old + " was here\n"}, want: []string{"a.go:2"}},
		{name: "every spelling", files: map[string]string{"a.txt": "agent" + "repl\nAGENT" + "_REPL\nAgent" + " REPL\nagent" + "Repl\n"},
			want: []string{"a.txt:1", "a.txt:2", "a.txt:3", "a.txt:4"}},
		{name: "a file's name", files: map[string]string{old + ".md": "clean\n"}, want: []string{old + ".md"}},
		{name: "a directory's name", files: map[string]string{old + "/a.md": "clean\n"}, want: []string{old}},
		{name: "the rename's own tree is exempt", files: map[string]string{"scripts/rename/map.mjs": old + "\n"}, want: nil},
		{name: "the one exempt line is not a site", files: map[string]string{oldNameExemptFile: oldNameExemptLine + "\n"}, want: nil},
		{name: "any other line of the exempt file is a site", files: map[string]string{oldNameExemptFile: "// " + old + "\n" + oldNameExemptLine + " // more\n"},
			want: []string{oldNameExemptFile + ":1", oldNameExemptFile + ":2"}},
		{name: "the exempt line in another file is a site", files: map[string]string{"daemon/internal/dlog/sink.go": oldNameExemptLine + "\n"},
			want: []string{"daemon/internal/dlog/sink.go:1"}},
		{name: "fetched packages are skipped", files: map[string]string{"node_modules/x/a.js": old + "\n"}, want: nil},
		{name: "a binary file's bytes are not text", files: map[string]string{"a.bin": old + "\x00"}, want: nil},
		{name: "a binary file's name is still judged", files: map[string]string{old + ".bin": "\x00"}, want: []string{old + ".bin"}},
		{name: "an image is a real binary", files: map[string]string{"a.PNG": "\x89PNG\x00" + old}, want: nil},
		{name: "a source file's raw NUL is reported and its text still read", files: map[string]string{"a.ts": "// " + old + "\nconst k = `a\x00b`;\n"},
			want: []string{"a.ts:1"}, wantNULs: []string{"a.ts:2"}},
		{name: "a file of no known extension is source", files: map[string]string{"bin/run": "#!/bin/sh\n\x00\n"}, wantNULs: []string{"bin/run:2"}},
		{name: "an escaped NUL is text", files: map[string]string{"a.ts": "const k = `a\\u0000b`;\n"}, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			root := t.TempDir()
			for rel, body := range tt.files {
				full := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// Act.
			got, gotNULs, err := oldNameSites(root)

			// Assert.
			if err != nil {
				t.Fatalf("oldNameSites: %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("oldNameSites = %v, want %v", got, tt.want)
			}
			if !slices.Equal(gotNULs, tt.wantNULs) {
				t.Fatalf("oldNameSites' raw NULs = %v, want %v", gotNULs, tt.wantNULs)
			}
		})
	}
}

func TestOldNameSitesNamesAnUnreadableTree(t *testing.T) {
	// Act.
	_, _, err := oldNameSites(filepath.Join(t.TempDir(), "gone"))

	// Assert.
	if err == nil {
		t.Fatal("oldNameSites of a missing root = nil error, want the walk's failure")
	}
}

func TestHoldsOldNameAgreesWithThePattern(t *testing.T) {
	head, tail := "agent", "repl"
	for _, src := range []string{
		"", tail, head, head + tail, head + "-" + tail, head + "_" + tail, head + " " + tail, strings.ToUpper(head + "-" + tail),
		"x" + head + tail + "x", head + "--" + tail, head + "." + tail, head + "\n" + tail, "gent-" + tail, "-" + tail,
		tail + " " + head + " " + tail + "ace", "replace the agent's reply", head + tail[:3],
		"\xff" + head + "-" + tail, "\u212a " + head + "_" + tail,
	} {
		t.Run(src, func(t *testing.T) {
			// Act
			got := holdsOldName([]byte(src))

			// Assert
			if want := oldProductName.MatchString(src); got != want {
				t.Fatalf("holdsOldName(%q) = %v, the pattern says %v", src, got, want)
			}
		})
	}
}
