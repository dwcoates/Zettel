package reuse

import (
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"zettel/testrun/internal/confine/confinetest"
)

func TestSpecifiers(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{"a static import", `import { a } from "./a.js";`, []string{"./a.js"}},
		{"a re-export", `export * from '../b';`, []string{"../b"}},
		{"a side-effect import", `import "./setup";`, []string{"./setup"}},
		{"a dynamic import", `await import( "./lazy" )`, []string{"./lazy"}},
		{"a require", `const x = require("./cjs")`, []string{"./cjs"}},
		{"a mocked module", `vi.mock("./dep", () => ({}))`, []string{"./dep"}},
		{"a file URL", `new URL("./fixture.json", import.meta.url)`, []string{"./fixture.json"}},
		{"a file URL that does not begin with ./", `new URL("fixtures/a.json", import.meta.url)`, []string{"./fixtures/a.json"}},
		{"a hidden file's URL", `new URL(".npmrc", import.meta.url)`, []string{"./.npmrc"}},
		{"a URL that leads elsewhere by itself", `new URL("https://host/a", import.meta.url); new URL("/a", import.meta.url)`, []string{"https://host/a", "/a"}},
		{"a bare package", `import { it } from "vitest";`, []string{"vitest"}},
		{"each once, in order", `import "./b"; import "./a"; import "./b";`, []string{"./b", "./a"}},
		{"a computed path names nothing", "import(`./${name}`)", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := Specifiers([]byte(tt.src))

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("Specifiers = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolve(t *testing.T) {
	root := confinetest.WriteTree(t, map[string]string{
		"p/src/a.ts":         "",
		"p/src/b.tsx":        "",
		"p/src/c.mts":        "",
		"p/src/d/index.ts":   "",
		"p/src/index.ts":     "",
		"p/index.ts":         "",
		"p/src/e.js":         "",
		"p/src/style.css":    "",
		"p/src/data.json":    "",
		"p/src/real.js":      "",
		"p/src/real.ts":      "",
		"p/src/twinned.jsx":  "",
		"p/src/twinned2.tsx": "",
	})
	tests := []struct {
		spec    string
		want    []string
		wantErr bool
	}{
		{spec: "./a", want: []string{"p/src/a.ts"}},
		{spec: "./a.js", want: []string{"p/src/a.ts"}},
		{spec: "./b.jsx", want: []string{"p/src/b.tsx"}},
		{spec: "./c.mjs", want: []string{"p/src/c.mts"}},
		{spec: "./d", want: []string{"p/src/d/index.ts"}},
		{spec: ".", want: []string{"p/src/index.ts"}},
		{spec: "..", want: []string{"p/index.ts"}},
		{spec: "./e", want: []string{"p/src/e.js"}},
		// Which of two is taken is each tool's own order, so both are held.
		{spec: "./real.js", want: []string{"p/src/real.js", "p/src/real.ts"}},
		{spec: "./real", want: []string{"p/src/real.js", "p/src/real.ts"}},
		{spec: "./style.css?raw", want: []string{"p/src/style.css"}},
		{spec: "./data", want: []string{"p/src/data.json"}},
		{spec: "./missing"},
		{spec: "vitest"},
		{spec: "../../../../outside", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.spec, func(t *testing.T) {
			// Arrange
			g := NewImportGraph(root)

			// Act
			got, err := g.resolve("p/src", tt.spec)

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("resolve = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestClosureFollowsLocalImportsTransitivelyAndOnce(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{
		"p/test/x.test.ts": `import { a } from "../src/a"; import { it } from "vitest";`,
		"p/src/a.ts":       `import { b } from "./b"; import css from "./a.css?raw";`,
		"p/src/b.ts":       `import { a } from "./a";`,
		"p/src/a.css":      `@import "./never-followed.css";`,
		"p/src/other.ts":   "",
	})
	g := NewImportGraph(root)

	// Act
	got, err := g.Closure([]string{"p/test/x.test.ts"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"p/src/a.css", "p/src/a.ts", "p/src/b.ts", "p/test/x.test.ts"}
	if !slices.Equal(got, want) {
		t.Fatalf("Closure = %q, want %q", got, want)
	}
}

func TestClosureFailures(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		entry string
		want  string
	}{
		{"an entry that is not a file", map[string]string{"p/a.ts": ""}, "p/gone.ts", "is not a file"},
		{"an import out of the checkout", map[string]string{"p/a.ts": `import "../../x"`}, "p/a.ts", "resolves outside the checkout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			g := NewImportGraph(confinetest.WriteTree(t, tt.files))

			// Act
			_, err := g.Closure([]string{tt.entry})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestSetupFilesAreReadFromTheConfigAndTheConfigsItImports(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{
		"p/vitest.integration.config.ts": `import base from "./vitest.config"; export default { test: { setupFiles: ["./test/i-setup.ts"] } }`,
		"p/vitest.config.ts":             `export default { test: { setupFiles: ["./test/setup.ts", './test/worker.ts'] } }`,
		"p/test/setup.ts":                "",
		"p/test/worker.ts":               "",
		"p/test/i-setup.ts":              "",
	})
	g := NewImportGraph(root)

	// Act
	got, err := g.SetupFiles("p/vitest.integration.config.ts")

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"p/test/setup.ts", "p/test/worker.ts", "p/test/i-setup.ts"}
	if !slices.Equal(got, want) {
		t.Fatalf("SetupFiles = %q, want %q", got, want)
	}
}

func TestAMissingSetupFileIsAnError(t *testing.T) {
	// Arrange
	g := NewImportGraph(confinetest.WriteTree(t, map[string]string{"p/vitest.config.ts": `export default { test: { setupFiles: ["./gone.ts"] } }`}))

	// Act
	_, err := g.SetupFiles("p/vitest.config.ts")

	// Assert
	if err == nil || !strings.Contains(err.Error(), "names the setup file p/gone.ts") {
		t.Fatalf("err = %v", err)
	}
}

func TestClosurePlacesAJavaScriptModulesDeclarations(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{
		"p/a.test.ts":   `import { g } from "./guard.mjs";`,
		"p/guard.mjs":   "export const g = 1",
		"p/guard.d.mts": "export const g: number",
	})

	// Act
	got, err := NewImportGraph(root).Closure([]string{"p/a.test.ts"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"p/a.test.ts", "p/guard.d.mts", "p/guard.mjs"}; !slices.Equal(got, want) {
		t.Fatalf("Closure = %q, want %q", got, want)
	}
}

func TestClosureFollowsImportMetaGlobs(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{
		"p/test/x.test.ts":        `const s = import.meta.glob(["../src/**/*.ts", "!../src/skip.ts", "./webkit/*-page.ts"], { query: "?raw" });`,
		"p/src/a.ts":              "",
		"p/src/deep/b.ts":         "",
		"p/src/c.css":             "",
		"p/test/webkit/x-page.ts": "",
		"p/test/webkit/y.ts":      "",
	})

	// Act
	got, err := NewImportGraph(root).Closure([]string{"p/test/x.test.ts"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"p/src/a.ts", "p/src/deep/b.ts", "p/test/webkit/x-page.ts", "p/test/x.test.ts"}
	if !slices.Equal(got, want) {
		t.Fatalf("Closure = %q, want %q", got, want)
	}
}

// Vite lists the directories a glob walks, so a file added to one may be a new
// import.
func TestReadTreesPlacesEveryDirectoryAGlobWalks(t *testing.T) {
	tests := []struct {
		name, glob string
		want       []string
	}{
		{name: "a glob over a subtree", glob: "../src/**/*.ts", want: []string{"p/src"}},
		{name: "a glob within one directory", glob: "./webkit/*-page.ts", want: []string{"p/test/webkit"}},
		{name: "one file by its name", glob: "../src/a.ts", want: []string{"p/src"}},
		{name: "a directory that is not there", glob: "./gone/*.ts"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, map[string]string{
				"p/test/x.test.ts":        "import.meta.glob(\"" + tt.glob + "\")",
				"p/test/webkit/x-page.ts": "",
				"p/src/a.ts":              "",
			})

			// Act
			got, err := NewImportGraph(root).ReadTrees([]string{"p/test/x.test.ts"})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("ReadTrees = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAComputedImportIsRefused(t *testing.T) {
	allowed := map[string]map[string]string{"p/a.ts": {"import(allowed)": "it loads what it wrote"}}
	tests := []struct {
		name, src, want string
	}{
		{name: "a computed path", src: "const m = await import(file);", want: "p/a.ts imports by a computed path (import(file))"},
		{name: "one behind an import of a quoted path", src: "import(\"./a.js\"); import(file);", want: "(import(file))"},
		{name: "a glob from the root", src: "import.meta.glob(\"/src/*.ts\")", want: "(import.meta.glob(\"/src/*.ts\"))"},
		{name: "an import from the root", src: "import(\"/src/a.ts\")", want: "(import(\"/src/a.ts\"))"},
		{name: "a static import from the root", src: "import { a } from \"/src/a.ts\";", want: "(from \"/src/a.ts\")"},
		{name: "a static import of a file URL", src: "import \"file:///a.js\";", want: "(import \"file:///a.js\")"},
		{name: "a static import in a comment", src: "// from \"/src/a.ts\""},
		{name: "a call that is named with why", src: "import(allowed);"},
		{name: "another in the file of a named one", src: "import(allowed); import(file);", want: "(import(file))"},
		{name: "a quoted path", src: "import(\"./a.js\")"},
		{name: "a relative glob and one it leaves out", src: "import.meta.glob([\"./*.ts\", \"!**/x.ts\"])"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			g := NewImportGraph(confinetest.WriteTree(t, map[string]string{"p/a.ts": tt.src}))

			// Act
			err := g.refuseComputedImports([]string{"p/a.ts"}, allowed)

			// Assert
			if tt.want == "" {
				if err != nil {
					t.Fatalf("err = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to hold %q", err, tt.want)
			}
		})
	}
}

func TestGlobRegexp(t *testing.T) {
	tests := []struct {
		glob, path string
		want       bool
		wantErr    bool
	}{
		{glob: "p/src/**/*.ts", path: "p/src/a.ts", want: true},
		{glob: "p/src/**/*.ts", path: "p/src/x/y/a.ts", want: true},
		{glob: "p/src/**/*.ts", path: "p/src/a.css"},
		{glob: "p/*-page.ts", path: "p/x-page.ts", want: true},
		{glob: "p/*-page.ts", path: "p/d/x-page.ts"},
		{glob: "p/?.ts", path: "p/a.ts", want: true},
		{glob: "p/{a,b}.ts", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.glob+" "+tt.path, func(t *testing.T) {
			// Act
			re, err := globRegexp(tt.glob)

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if err == nil && re.MatchString(tt.path) != tt.want {
				t.Fatalf("%s matches %s = %v, want %v", re, tt.path, !tt.want, tt.want)
			}
		})
	}
}

func TestReadTreesPlacesEveryDirectoryAFileNamesThroughImportMetaURL(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{
		"p/test/scan.test.ts":  `const SRC = fileURLToPath(new URL("../src/", import.meta.url)); const F = new URL("./fixture.json", import.meta.url); const D = new URL("../data", import.meta.url); const M = new URL("../missing/", import.meta.url);`,
		"p/test/fixture.json":  `{}`,
		"p/test/style.css":     `/* new URL("../src/", import.meta.url) in a stylesheet is never read */`,
		"p/src/a.ts":           "",
		"p/data/rows.csv":      "",
		"p/test/other.test.ts": `import { it } from "vitest";`,
		"p/test/root.ts":       `const ROOT = new URL("../..", import.meta.url); const SLASHED = new URL("../../", import.meta.url);`,
	})
	g := NewImportGraph(root)

	tests := []struct {
		name  string
		files []string
		want  []string
	}{
		{name: "a directory URL, with or without its trailing slash, is a tree; a file URL and a missing path are not", files: []string{"p/test/scan.test.ts", "p/test/fixture.json", "p/test/style.css"}, want: []string{"p/data", "p/src"}},
		{name: "a file naming no URL places no tree", files: []string{"p/test/other.test.ts"}, want: []string{}},
		{name: "the checkout's root, with or without its trailing slash, is a base for paths and no tree", files: []string{"p/test/root.ts"}, want: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := g.ReadTrees(tt.files)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("ReadTrees = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestADirectoryEveryTestFileWouldReadIsRefused(t *testing.T) {
	tests := []struct {
		name, src string
		// want is what the error holds, empty when the directory is allowed.
		want string
	}{
		{name: "a directory URL", src: `aliasesFor(new URL("../lib/", import.meta.url));`,
			want: `p/vitest.config.ts names the directory lib (new URL("../lib/", import.meta.url)), and every test file of the suite reads this file`},
		{name: "one without its trailing slash", src: `new URL("../lib", import.meta.url)`, want: `(new URL("../lib", import.meta.url))`},
		{name: "the module's own directory", src: `new URL(".", import.meta.url)`, want: `names the directory p (new URL(".", import.meta.url))`},
		{name: "one that does not begin with ./", src: `new URL("inner/", import.meta.url)`, want: `names the directory p/inner (new URL("inner/", import.meta.url))`},
		{name: "a glob", src: `import.meta.glob("../lib/*.ts")`, want: `names the directory lib (import.meta.glob("../lib/*.ts"))`},
		{name: "a file URL", src: `new URL("../lib/a.ts", import.meta.url)`},
		{name: "a missing directory", src: `new URL("./gone/", import.meta.url)`},
		{name: "the checkout's root", src: `new URL("..", import.meta.url)`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			g := NewImportGraph(confinetest.WriteTree(t, map[string]string{
				"p/vitest.config.ts": tt.src, "p/inner/x": "", "lib/a.ts": "",
			}))

			// Act
			err := g.refuseTrees([]string{"p/vitest.config.ts"})

			// Assert
			if tt.want == "" {
				if err != nil {
					t.Fatalf("err = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to hold %q", err, tt.want)
			}
		})
	}
}

func TestReadTreesRefusesADirectoryOutsideTheCheckout(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{
		"p/test/scan.test.ts": `const SRC = new URL("../../../", import.meta.url);`,
	})

	// Act
	_, err := NewImportGraph(root).ReadTrees([]string{"p/test/scan.test.ts"})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "outside the checkout") {
		t.Fatalf("err = %v, want one naming the checkout", err)
	}
}

// TestAGraphReadsEachFileOnce answers a file's imports and its URL
// directories from one read, whichever is asked first and however often.
func TestAGraphReadsEachFileOnce(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{
		"p/test/scan.test.ts": `import "./walk"; const SRC = new URL("../src/", import.meta.url);`,
		"p/test/walk.ts":      `const D = new URL("../data", import.meta.url);`,
		"p/src/a.ts":          "",
		"p/data/rows.csv":     "",
	})
	g := NewImportGraph(root)
	files, err := g.Closure([]string{"p/test/scan.test.ts"})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		write(t, root, f, "")
	}

	// Act
	trees, err := g.ReadTrees(files)
	again, err2 := g.Closure([]string{"p/test/scan.test.ts"})

	// Assert
	if err := errors.Join(err, err2); err != nil {
		t.Fatal(err)
	}
	if want := []string{"p/data", "p/src"}; !slices.Equal(trees, want) {
		t.Errorf("ReadTrees = %q, want %q from the closure's own read", trees, want)
	}
	if !slices.Equal(again, files) {
		t.Errorf("Closure = %q, want %q again", again, files)
	}
}

func TestAGraphNeverKeepsAFailedRead(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{"p/src/a.ts": ""})
	g := NewImportGraph(root)
	if _, err := g.ReadTrees([]string{"p/late.ts"}); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want the missing file's", err)
	}
	write(t, root, "p/late.ts", `new URL("./src/", import.meta.url)`)

	// Act
	got, err := g.ReadTrees([]string{"p/late.ts"})

	// Assert
	if err != nil || !slices.Equal(got, []string{"p/src"}) {
		t.Fatalf("ReadTrees = %q, %v; want the file read again", got, err)
	}
}

func TestAFailedStatIsAnError(t *testing.T) {
	// Arrange: a name longer than the file system takes is neither there nor
	// absent.
	g := NewImportGraph(confinetest.WriteTree(t, map[string]string{"p/a.ts": ""}))
	long := "p/" + strings.Repeat("x", 4096)

	// Act
	_, err := g.isFile(long)
	_, err2 := g.isDir(long)

	// Assert
	if err == nil || err2 == nil {
		t.Fatalf("errors = %v, %v; want both asks refused", err, err2)
	}
}
