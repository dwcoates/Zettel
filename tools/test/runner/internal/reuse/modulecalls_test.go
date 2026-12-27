package reuse

import (
	"reflect"
	"testing"
)

func TestModuleCalls(t *testing.T) {
	// followed is a call whose module the scan names, and computed one it cannot.
	followed := func(names ...string) []moduleCall { return []moduleCall{{names: names, quoted: true}} }
	computed := func(text string) []moduleCall { return []moduleCall{{text: text}} }
	tests := []struct {
		name, src string
		want      []moduleCall
	}{
		{"an import", `await import( './a.js' )`, followed("./a.js")},
		{"a require", `require("./a.cjs")`, followed("./a.cjs")},
		{"an import behind a comment", `import(/* lazily */ "./a.js")`, followed("./a.js")},
		{"an import behind a line comment", "import(// lazily\n \"./a.js\")", followed("./a.js")},
		{"an import on its own line", "import(\n  \"./a.js\",\n)", followed("./a.js")},
		{"an import with attributes", `import("./a.json", { with: { type: "json" } })`, followed("./a.json")},
		{"a mock", `vi.mock("./a.js", () => ({}))`, followed("./a.js")},
		{"a mock through vitest's own name", `vitest.doMock("./a.js")`, followed("./a.js")},
		{"what a mock replaces", `vi.importMock("./a.js")`, followed("./a.js")},
		{"a type argument", `vi.importActual<Map<A, () => B>>("./a.js")`, followed("./a.js")},
		{"a glob", `import.meta.glob("./*.ts", { eager: true })`, []moduleCall{{glob: true, names: []string{"./*.ts"}, quoted: true}}},
		{"a glob of a type", `import.meta.glob<string>("./*.ts")`, []moduleCall{{glob: true, names: []string{"./*.ts"}, quoted: true}}},
		{"a glob of a list", "import.meta.glob([\n './*.ts',\n '!./b.ts',\n])", []moduleCall{{glob: true, names: []string{"./*.ts", "!./b.ts"}, quoted: true}}},

		{"a variable", `import(file)`, computed(`import(file)`)},
		{"a template", "import(`./${name}.js`)", computed("import(`./${name}.js`)")},
		{"a path begun with a quoted part", `import("./x/" + name)`, computed(`import("./x/" + name)`)},
		{"an escape in a path", `import("./\x61.js")`, computed(`import("./\x61.js")`)},
		{"a parenthesis in a string of the call", `import(at(")"))`, computed(`import(at(")"))`)},
		{"a call over lines", "import(\n  file,\n)", computed(`import( file, )`)},
		{"a variable behind a comment", `import(/* @vite-ignore */ url)`, computed(`import(/* @vite-ignore */ url)`)},
		{"a variable behind a type argument", `vi.importActual<typeof x>(file)`, computed(`vi.importActual<typeof x>(file)`)},
		{"a call behind a block comment on its line", `/* why */ import(file)`, computed(`import(file)`)},
		{"a require under another name", `const load = createRequire(here); load(file);`, computed(`load(file)`)},
		{"a require called where it is made", `createRequire(from)(file)`, computed(`createRequire(from)(file)`)},
		{"a require made by a module's own function", `const load = actual.createRequire(here); load(file);`, computed(`load(file)`)},
		{"a variable behind a string that holds a comment's mark", `const s = "a // b"; import(file)`, computed(`import(file)`)},
		{"a quoted path in a comment", `// import("./a.js") loads it`, followed("./a.js")},
		{"a glob from another base", `import.meta.glob("./*.ts", { base: "../src" })`, []moduleCall{{glob: true, names: []string{"./*.ts"}, text: `import.meta.glob("./*.ts", { base: "../src" })`}}},
		{"a glob of a directory named base", `import.meta.glob("./base/*.ts")`, []moduleCall{{glob: true, names: []string{"./base/*.ts"}, quoted: true}}},
		{"a glob of a variable", `import.meta.glob(pattern)`, []moduleCall{{glob: true, text: `import.meta.glob(pattern)`}}},
		{"a glob of a list that holds a variable", `import.meta.glob(["./*.ts", more])`, []moduleCall{{glob: true, names: []string{"./*.ts"}, text: `import.meta.glob(["./*.ts", more])`}}},

		{"a line comment", `x(); // then import(file) loads it`, nil},
		{"a line that is a comment", `// import(file) loads it`, nil},
		{"a block comment", "/**\n * What import(file) loads.\n */", nil},
		{"a longer name", `loader.required(file); important(file);`, nil},
		{"an import that is no call", `import { a } from "./a.js"; import.meta.url;`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := moduleCalls([]byte(tt.src))

			// Assert: the text is what a refusal quotes, so it is held for those alone.
			for i := range got {
				if got[i].at = 0; got[i].quoted {
					got[i].text = ""
				}
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("moduleCalls = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// vitest documents a mock of an import, which loads nothing the import does not.
func TestAMockOfAnImportIsThatImport(t *testing.T) {
	// Act
	src := []byte(`vi.mock(import("./a.js"), make)`)

	// Assert
	if got := Specifiers(src); !reflect.DeepEqual(got, []string{"./a.js"}) {
		t.Errorf("Specifiers = %q, want ./a.js", got)
	}
	if got := computedImports(src); got != nil {
		t.Errorf("computedImports = %q, want none", got)
	}
}
