package checkoutscans

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// defaultHomePath matches every spelling of a default path of Zettel's home.
// It is assembled from halves so this file does not itself spell one.
var defaultHomePath = regexp.MustCompile(strings.Join([]string{
	`\.claude` + `-emacs`,
	`\.cache` + `/zettel`,
	`"\.cache"` + `, "zettel"`,
	`XDG_CACHE` + `_HOME[^_]*zettel`,
	`Application Support` + `/Zettel`,
	`\.local/share` + `/zettel`,
}, "|"))

// homePathKinds are the files read for a default path, by extension.
var homePathKinds = []string{".go", ".ts", ".mjs", ".el", ".sh", ".swift", ".json", ".yml", ".md", ".org"}

// homePathOwners may spell a default path: each runtime's one resolver, the
// contract they share, the contract's shell harness, and the user guide, which
// tells a person where their own files go.
var homePathOwners = regexp.MustCompile(`^(src/proto/vocab/home\.json|src/logging/(go/zettelhome/[a-z_]+\.go|ts/home\.ts)|` +
	`tools/lib/(test-)?lib-home\.sh|src/emacs/lisp/home\.el|src/launcher/Sources/ZettelLauncher/Home\.swift|docs/user/USER-GUIDE\.md)$`)

// homePathExempt reports whether rel is never read: the rename's own tooling,
// and the investigations and the changelog, which describe the old layout; and
// generated output, dist and every dot-directory, which holds only a tool's
// cache or build output, or a tool's settings.
func homePathExempt(rel string) bool {
	if path.Base(rel) == "REMEDIATION-CHANGELOG.md" {
		return true
	}
	for _, dir := range strings.Split(path.Dir(rel), "/") {
		if dir == "dist" || dir == "rename" || dir == "investigations" || (strings.HasPrefix(dir, ".") && dir != ".") {
			return true
		}
	}
	return false
}

// homePathSites is every place among root's files that spells a default path
// of the home outside its owners, as `path:line`, with how many files it read.
func homePathSites(root string, files []string) (sites []string, checked int, err error) {
	for _, rel := range files {
		if !slices.Contains(homePathKinds, path.Ext(rel)) || homePathExempt(rel) || homePathOwners.MatchString(rel) {
			continue
		}
		src, err := read(root, rel)
		if err != nil {
			return nil, checked, err
		}
		checked++
		if !defaultHomePath.MatchString(src) {
			continue
		}
		for i, line := range strings.Split(src, "\n") {
			if defaultHomePath.MatchString(line) {
				sites = append(sites, fmt.Sprintf("%s:%d", rel, i+1))
			}
		}
	}
	return sites, checked, nil
}

// Every runtime resolves Zettel's home in one place (tools/lib/lib-home.sh says the
// rule), so a path joined anywhere else would keep pointing at the default
// when the home moves.
func TestNoFileButTheResolversSpellsADefaultHomePath(t *testing.T) {
	// Arrange
	root, files := realSources(t)

	// Act
	sites, checked, err := homePathSites(root, files)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("no file was read; the scan checked nothing")
	}
	for _, owner := range []string{"src/proto/vocab/home.json", "tools/lib/lib-home.sh", "src/emacs/lisp/home.el"} {
		if !slices.Contains(files, owner) {
			t.Errorf("%s, which owns the default paths, is no longer in the checkout: this scan's owners moved", owner)
		}
	}
	if len(sites) > 0 {
		t.Fatalf("these spell a default path of Zettel's home instead of asking their runtime's resolver:\n  %s", strings.Join(sites, "\n  "))
	}
}

func TestHomePathSites(t *testing.T) {
	cache := ".cache" + "/zettel"
	tests := []struct {
		name string
		file string
		body string
		want []string
	}{
		{name: "a clean file", file: "a.go", body: "package a\n"},
		{name: "the old home", file: "a.el", body: "x\n(f \"~/.claude" + "-emacs/x\")\n", want: []string{"a.el:2"}},
		{name: "the cache", file: "a.sh", body: "d=~/" + cache + "\n", want: []string{"a.sh:1"}},
		{name: "the cache joined part by part", file: "a.go", body: `filepath.Join(h, ".cache"` + `, "zettel")`, want: []string{"a.go:1"}},
		{name: "the XDG cache", file: "a.ts", body: "${XDG_CACHE" + "_HOME}/zettel", want: []string{"a.ts:1"}},
		{name: "the macOS home", file: "a.swift", body: "Library/Application Support" + "/Zettel", want: []string{"a.swift:1"}},
		{name: "the Linux home", file: "a.md", body: "~/.local/share" + "/zettel", want: []string{"a.md:1"}},
		{name: "a kind that is not read", file: "a.txt", body: cache},
		{name: "a resolver", file: "tools/lib/lib-home.sh", body: cache},
		{name: "a file named as a resolver elsewhere", file: "x/tools/lib/lib-home.sh", body: cache, want: []string{"x/tools/lib/lib-home.sh:1"}},
		{name: "the rename's tooling", file: "scripts/rename/a.mjs", body: cache},
		{name: "an investigation", file: "docs/investigations/a.md", body: cache},
		{name: "the changelog", file: "docs/operations/REMEDIATION-CHANGELOG.md", body: cache},
		{name: "built output", file: "src/webapp/dist/a.json", body: cache},
		{name: "a dot-directory", file: "webapp/.x/a.json", body: cache},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := plant(t, map[string]string{tt.file: tt.body})

			// Act
			got, _, err := homePathSites(root, []string{tt.file})

			// Assert
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("homePathSites = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestHomePathSitesNamesAFileItCannotRead(t *testing.T) {
	// Act
	_, _, err := homePathSites(t.TempDir(), []string{"gone.go"})

	// Assert
	if err == nil {
		t.Fatal("a file that cannot be read answered no error")
	}
}
