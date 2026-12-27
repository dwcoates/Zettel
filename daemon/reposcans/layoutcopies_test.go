package reposcans

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
)

// NO RUNNING COMPONENT HOLDS ITS OWN COPY OF A PATH THE LAYOUT NAMES. A
// landing moves a directory by rewriting .zettel/layout.json, under a daemon,
// shim and Emacs that already run; a path one of them compiled in is one the
// landing cannot rewrite. Each runtime asks its resolver of
// proto/vocab/layout.json instead.

// layoutCopies is every file that may hold a listed location as written, with
// the entries it may and why. An allowance nothing uses fails the scan.
var layoutCopies = map[string]struct {
	entries []string
	why     string
}{
	"daemon/internal/deploy/builder.go":        {[]string{"daemon", "shim", "webapp"}, "the staged paths under build-frontend.sh's --out, an interface the layout does not move"},
	"daemon/cmd/zettel/graph.go":               {[]string{"emacs_init"}, "the emacs executable in the Emacs app, not the init directory"},
	"agent-shim/claude/shim/src/metaprompt.ts": {[]string{"metaprompt"}, "the person's own config/metaprompt.md in Zettel's home"},
	"lisp/spell.el":                            {[]string{"requirements_manifest"}, "the Emacs layer's own manifest, beside its modules"},
	"emacs/init.el":                            {[]string{"emacs_init"}, "emacs/packages in Zettel's home"},
	"emacs/zettel-prepare.el":                  {[]string{"emacs_init"}, "emacs/packages in Zettel's home"},
	"emacs/zettel-prepared.el":                 {[]string{"emacs_init"}, "emacs/prepared in Zettel's home"},
	"emacs/early-init.el":                      {[]string{"elisp"}, "the one load of the resolver itself, read only as Emacs starts"},
	"config.el":                                {[]string{"doom"}, "a Doom configuration's entry, read only as Emacs starts"},
	"doctor.el":                                {[]string{"doom"}, "doom doctor's entry, run from the checkout as it stands"},
	"packages.el":                              {[]string{"doom"}, "doom sync's entry, run from the checkout as it stands"},
	"doom/app/zettel/adapter.el":               {[]string{"elisp"}, "what Doom loads at its start to find the Lisp, so a move needs a restart"},
	"doom/app/zettel/doctor.el":                {[]string{"elisp"}, "doom doctor's own load of the Lisp, run from the checkout as it stands"},
}

// layoutScripts are the shell entries that run while a landing changes the
// checkout under an install. The build, lint and test scripts run from the one
// commit they are part of, so the landing that moves a path rewrites them.
var layoutScripts = []string{
	"bin/zettel", "bin/zettel-emacs", "bin/zettel-emacs-refresh", "bin/lib-emacs.sh",
	"bin/zettel-runtime", "bin/requirements.sh", "bin/readiness-report.sh",
	"scripts/bounce-zettel-forcefully.sh",
}

// layoutScanned reports whether rel is a source of a running component: Go,
// the shim's TypeScript, elisp, or one of the shell entries. Tests, test
// support and the test runner are not.
func layoutScanned(rel string) bool {
	if slices.Contains(layoutScripts, rel) {
		return true
	}
	for _, outside := range []string{"proto/gen/", "tools/test/", "tests/e2e/", "daemon/integration/", "daemon/reposcans/", "docs/", "lisp/testsupport/"} {
		if strings.HasPrefix(rel, outside) {
			return false
		}
	}
	name := filepath.Base(rel)
	for _, dir := range strings.Split(filepath.ToSlash(filepath.Dir(rel)), "/") {
		if dir == "test" || strings.HasSuffix(dir, "test") {
			return false
		}
	}
	switch filepath.Ext(rel) {
	case ".go":
		return !strings.HasSuffix(name, "_test.go")
	case ".el":
		return !strings.HasPrefix(name, "test-") && !strings.HasPrefix(rel, "bin/")
	case ".ts":
		return strings.HasPrefix(rel, "agent-shim/claude/shim/src/")
	}
	return false
}

var (
	tsTokens    = regexp.MustCompile("(?s)(\"(?:\\\\.|[^\"\\\\\n])*\"|'(?:\\\\.|[^'\\\\\n])*'|`[^`]*`)|//[^\n]*|/\\*.*?\\*/")
	tsJoin      = regexp.MustCompile(`\b(?:join|resolve)\(([^()]*)\)`)
	elTokens    = regexp.MustCompile(`(?s)("(?:\\.|[^"\\])*")|\?\\?.|;[^\n]*`)
	elExpand    = regexp.MustCompile(`expand-file-name\s+("[^"\s]*")`)
	shellJoin   = regexp.MustCompile(`\$\{?(?:MODULE|MODULE_DIR|ROOT)\}?/([A-Za-z0-9_./-]+)`)
	shellSaying = regexp.MustCompile(`\b(?:refuse|die|err|say|fail|echo|printf)\b|FIX=`)
)

// compiledPaths answers every path src writes down, as the runtime rel's
// extension names writes one: a whole string literal, the literals a join puts
// together, and in shell a path beneath the checkout. A single word is a path
// only where it is joined or expanded as one.
func compiledPaths(rel string, src []byte) (paths, joined []string, err error) {
	switch filepath.Ext(rel) {
	case ".go":
		file, err := parser.ParseFile(token.NewFileSet(), rel, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, nil, err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BasicLit:
				if v, err := strconv.Unquote(n.Value); n.Kind == token.STRING && err == nil {
					paths = append(paths, v)
				}
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Join" {
					var run []string
					for _, arg := range n.Args {
						lit, ok := arg.(*ast.BasicLit)
						if !ok || lit.Kind != token.STRING {
							if len(run) > 0 {
								joined = append(joined, strings.Join(run, "/"))
							}
							run = nil
							continue
						}
						v, _ := strconv.Unquote(lit.Value)
						run = append(run, v)
					}
					if len(run) > 0 {
						joined = append(joined, strings.Join(run, "/"))
					}
				}
			}
			return true
		})
	case ".ts":
		code := tsTokens.ReplaceAllString(string(src), "$1")
		for _, lit := range tsTokens.FindAllString(code, -1) {
			paths = append(paths, strings.Trim(lit, "\"'`"))
		}
		for _, call := range tsJoin.FindAllStringSubmatch(code, -1) {
			var run []string
			for _, lit := range tsTokens.FindAllString(call[1], -1) {
				run = append(run, strings.Trim(lit, "\"'`"))
			}
			if len(run) > 0 {
				joined = append(joined, strings.Join(run, "/"))
			}
		}
	case ".el":
		code := elTokens.ReplaceAllString(string(src), "$1")
		for _, lit := range elTokens.FindAllString(code, -1) {
			if strings.HasPrefix(lit, `"`) {
				paths = append(paths, strings.Trim(lit, `"`))
			}
		}
		for _, call := range elExpand.FindAllStringSubmatch(code, -1) {
			joined = append(joined, strings.Trim(call[1], `"`))
		}
	default:
		for _, line := range strings.Split(string(src), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#") || shellSaying.MatchString(line) {
				continue
			}
			for _, m := range shellJoin.FindAllStringSubmatch(line, -1) {
				joined = append(joined, m[1])
			}
		}
	}
	return paths, joined, nil
}

// copiedEntries answers the entries of locations that src holds a copy of,
// sorted.
func copiedEntries(rel string, src []byte, locations map[string]string) ([]string, error) {
	paths, joined, err := compiledPaths(rel, src)
	if err != nil {
		return nil, err
	}
	clean := func(v string) string {
		for {
			trimmed := strings.TrimPrefix(strings.TrimPrefix(v, "../"), "./")
			if trimmed == v {
				return strings.TrimSuffix(v, "/")
			}
			v = trimmed
		}
	}
	found := map[string]bool{}
	for name, location := range locations {
		for _, v := range paths {
			// A literal with a space is prose, and a lone word names no path.
			if strings.ContainsAny(v, " \t\n") {
				continue
			}
			c := clean(v)
			if (c == location && strings.ContainsAny(location, "/.")) || strings.HasPrefix(c, location+"/") {
				found[name] = true
			}
		}
		for _, v := range joined {
			if c := clean(v); c == location || strings.HasPrefix(c, location+"/") {
				found[name] = true
			}
		}
	}
	var names []string
	for name := range found {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

// layoutLocations reads every entry of the checkout's own layout file.
func layoutLocations(t *testing.T, root string) map[string]string {
	t.Helper()
	body, err := repofiles.ReadFile(filepath.Join(root, ".zettel", "layout.json"))
	if err != nil {
		t.Fatalf("read the layout: %v", err)
	}
	var layout struct {
		Sources   map[string]string `json:"sources"`
		Artifacts map[string]string `json:"artifacts"`
	}
	if err := json.Unmarshal(body, &layout); err != nil {
		t.Fatalf("decode the layout: %v", err)
	}
	all := map[string]string{}
	for _, group := range []map[string]string{layout.Sources, layout.Artifacts} {
		maps.Copy(all, group)
	}
	if len(all) == 0 {
		t.Fatal("the layout names no location")
	}
	return all
}

func TestNoRunningComponentCompilesInALayoutLocation(t *testing.T) {
	// Arrange
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	locations := layoutLocations(t, root)
	used := map[string][]string{}
	scanned := 0

	// Act
	err = repofiles.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !layoutScanned(rel) {
			return nil
		}
		src, err := repofiles.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		names, err := copiedEntries(rel, src, locations)
		if err != nil {
			return err
		}
		for _, name := range names {
			if !slices.Contains(layoutCopies[rel].entries, name) {
				t.Errorf("%s writes down %q, the layout's %q: ask the runtime's layout resolver for %q instead", rel, locations[name], name, name)
				continue
			}
			used[rel] = append(used[rel], name)
		}
		return nil
	})

	// Assert
	if err != nil {
		t.Fatalf("walk the checkout: %v", err)
	}
	if scanned == 0 {
		t.Fatal("the scan read no source")
	}
	for rel, allowed := range layoutCopies {
		for _, name := range allowed.entries {
			if !slices.Contains(used[rel], name) {
				t.Errorf("%s no longer writes down %q: remove its allowance", rel, name)
			}
		}
	}
}

func TestCopiedEntriesFindsEveryWayAPathIsWritten(t *testing.T) {
	locations := map[string]string{"vocab": "proto/vocab", "elisp": "lisp", "metaprompt": "metaprompt.md"}
	for _, tc := range []struct {
		name, rel, src string
		want           []string
	}{
		{"a Go literal", "a.go", `package a; var p = "proto/vocab"`, []string{"vocab"}},
		{"a Go literal beneath the location", "a.go", `package a; var p = "../../lisp/core.el"`, []string{"elisp"}},
		{"Go join segments after a root", "a.go", `package a; var p = filepath.Join(root, "proto", "vocab", "x.json")`, []string{"vocab"}},
		{"a Go join of a single word", "a.go", `package a; var p = filepath.Join(root, "lisp")`, []string{"elisp"}},
		{"a lone Go word", "a.go", `package a; var p = "lisp"`, nil},
		{"a Go comment", "a.go", "package a // proto/vocab", nil},
		{"Go prose", "a.go", `package a; var p = "read proto/vocab first"`, nil},
		{"a TypeScript literal", "a.ts", `const p = "metaprompt.md";`, []string{"metaprompt"}},
		{"TypeScript join segments", "a.ts", `path.join(root, "proto", "vocab")`, []string{"vocab"}},
		{"a TypeScript comment", "a.ts", `// "proto/vocab"` + "\n" + `/* 'lisp/x' */`, nil},
		{"an elisp literal", "a.el", `(load "lisp/core.el")`, []string{"elisp"}},
		{"an elisp expansion of a single word", "a.el", `(expand-file-name "lisp" root)`, []string{"elisp"}},
		{"an elisp comment and docstring", "a.el", ";; \"proto/vocab\"\n(defvar a nil \"Under proto/vocab now.\")", nil},
		{"a shell path beneath the checkout", "bin/x", `cat "$MODULE_DIR/proto/vocab/x.json"`, []string{"vocab"}},
		{"a shell comment and message", "bin/x", "# $ROOT/proto/vocab\ndie \"run $ROOT/lisp/x\"", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, err := copiedEntries(tc.rel, []byte(tc.src), locations)

			// Assert
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("copiedEntries = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}
