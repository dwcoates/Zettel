package suites

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"zettel/testrun/roster"
)

// runRecorder runs SCRIPT, a module, in a node process that loaded
// tools/test/runner/vitest/file-reads.mjs as a vitest worker does, with ROOT its
// checkout and its own directory, and answers the record it kept with every
// ROOT spelled "ROOT". ENV adds to its environment.
func runRecorder(t *testing.T, root, script string, env ...string) (record, output string, err error) {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	flag := strings.TrimPrefix(vitestReadsFlag(repo), "--execArgv=")
	out := filepath.Join(t.TempDir(), "reads")
	cmd := exec.Command("node", flag, "--input-type=module", "-e", script)
	cmd.Dir = root
	cmd.Env = append(append(os.Environ(), VitestReadsEnv+"="+out, VitestReadsRootEnv+"="+root), env...)
	printed, runErr := cmd.CombinedOutput()
	data, err := os.ReadFile(out)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(data), root, "ROOT"), string(printed), runErr
}

// checkoutOf is a checkout holding x.txt and the directory d with y.txt.
func checkoutOf(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "x.txt"), "x", 0o644)
	write(t, filepath.Join(root, "d", "y.txt"), "y", 0o644)
	return root
}

func TestTheRecorderNamesEveryReadOfTheCurrentTestFile(t *testing.T) {
	const onA = `globalThis.__vitest_worker__ = {filepath: process.cwd() + "/a.test.ts"};
`
	const fromA = `{"file":"ROOT/a.test.ts","kind":`
	tests := []struct {
		name   string
		script string
		want   string
	}{
		{name: "a named import's read", script: `import {readFileSync} from "node:fs"; ` + onA + `readFileSync("x.txt")`, want: fromA + `"read","path":"ROOT/x.txt"}` + "\n"},
		{name: "a default import's read", script: `import fs from "fs"; ` + onA + `fs.readFileSync(process.cwd() + "/d/../x.txt")`, want: fromA + `"read","path":"ROOT/x.txt"}` + "\n"},
		{name: "a promise's read", script: `import {readFile} from "node:fs/promises"; ` + onA + `await readFile("x.txt")`, want: fromA + `"read","path":"ROOT/x.txt"}` + "\n"},
		{name: "a read by file URL", script: `import {readFileSync} from "node:fs"; import {pathToFileURL} from "node:url"; ` + onA + `readFileSync(pathToFileURL("x.txt"))`, want: fromA + `"read","path":"ROOT/x.txt"}` + "\n"},
		{name: "a listing", script: `import {readdirSync} from "node:fs"; ` + onA + `readdirSync("d")`, want: fromA + `"list","path":"ROOT/d"}` + "\n"},
		{name: "a listing of the checkout itself", script: `import {readdirSync} from "node:fs"; ` + onA + `readdirSync(".")`, want: fromA + `"list","path":"ROOT"}` + "\n"},
		{name: "a look for a file that is not there", script: `import {existsSync} from "node:fs"; ` + onA + `existsSync("none")`, want: fromA + `"stat","path":"ROOT/none"}` + "\n"},
		{name: "a promise's lookup, as the WebKit pages' bundler makes", script: `import {access} from "node:fs/promises"; ` + onA + `await access("x.txt")`, want: fromA + `"stat","path":"ROOT/x.txt"}` + "\n"},
		{name: "a real path", script: `import {realpathSync} from "node:fs"; ` + onA + `realpathSync("x.txt")`, want: fromA + `"stat","path":"ROOT/x.txt"}` + "\n"},
		{name: "the system's own real path", script: `import {realpathSync} from "node:fs"; ` + onA + `realpathSync.native("x.txt")`, want: fromA + `"stat","path":"ROOT/x.txt"}` + "\n"},
		{name: "a link's target", script: `import {readlink} from "node:fs/promises"; ` + onA + `await readlink("none").catch(() => {})`, want: fromA + `"stat","path":"ROOT/none"}` + "\n"},
		{name: "a callback's look for a file", script: `import {exists} from "node:fs"; ` + onA + `exists("none", () => {})`, want: fromA + `"stat","path":"ROOT/none"}` + "\n"},
		{name: "a watch", script: `import {watch} from "node:fs"; ` + onA + `watch("x.txt").close()`, want: fromA + `"stat","path":"ROOT/x.txt"}` + "\n"},
		{name: "one read made twice is one line", script: `import {readFileSync} from "node:fs"; ` + onA + `readFileSync("x.txt"); readFileSync("x.txt")`, want: fromA + `"read","path":"ROOT/x.txt"}` + "\n"},
		{name: "an open for reading", script: `import {openSync} from "node:fs"; ` + onA + `openSync("x.txt")`, want: fromA + `"read","path":"ROOT/x.txt"}` + "\n"},
		{name: "an open that only writes", script: `import {openSync, constants} from "node:fs"; ` + onA + `openSync("w.txt", "w"); openSync("w.txt", constants.O_WRONLY)`},
		{name: "a read outside the checkout", script: `import {readdirSync} from "node:fs"; ` + onA + `readdirSync("/")`},
		{name: "a read while no test file is current", script: `import {readFileSync} from "node:fs"; readFileSync("x.txt")`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, output, err := runRecorder(t, checkoutOf(t), tt.script)

			// Assert
			if err != nil {
				t.Fatalf("node: %v\n%s", err, output)
			}
			if got != tt.want {
				t.Fatalf("record = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTheRecorderNamesAReadUnderTheCheckoutsRealPath(t *testing.T) {
	// Arrange: the checkout is told by a link to it.
	root := checkoutOf(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	for name, base := range map[string]string{"a read by its real path": root, "a read by the link": link} {
		t.Run(name, func(t *testing.T) {
			script := `import {readFileSync} from "node:fs"; globalThis.__vitest_worker__ = {filepath: process.env.BASE + "/a.test.ts"}; readFileSync(process.env.BASE + "/x.txt")`

			// Act
			got, output, err := runRecorder(t, root, script, VitestReadsRootEnv+"="+link, "BASE="+base)

			// Assert
			if err != nil {
				t.Fatalf("node: %v\n%s", err, output)
			}
			if want := `{"file":"ROOT/a.test.ts","kind":"read","path":"ROOT/x.txt"}` + "\n"; got != want {
				t.Fatalf("record = %q, want %q", got, want)
			}
		})
	}
}

func TestTheRecorderRefusesToRunWithoutItsPaths(t *testing.T) {
	for _, name := range []string{VitestReadsEnv, VitestReadsRootEnv} {
		t.Run(name, func(t *testing.T) {
			// Act
			_, output, err := runRecorder(t, checkoutOf(t), "", name+"=")

			// Assert
			if err == nil || !strings.Contains(output, name+" is not set") {
				t.Fatalf("err = %v, output = %s, want %s named", err, output, name)
			}
		})
	}
}

func TestEveryVitestChunkRecordsItsFilesReads(t *testing.T) {
	dir := t.TempDir()
	l := Layout{Repo: dir, Work: t.TempDir()}
	unit, err := vitestUnitsForBatches(l, roster.Suite{Name: "webapp"}, dir, soloBatches([]string{"a.test.ts"}))
	if err != nil {
		t.Fatal(err)
	}
	integration, err := vitestIntegrationSplits(l, roster.Suite{Name: "webapp", IntegrationConfig: "i.config.ts"}, dir, soloBatches([]string{"a.test.ts"}))
	if err != nil {
		t.Fatal(err)
	}
	for name, split := range map[string]Split{"a unit chunk": unit.Splits[0], "an integration chunk": integration[0]} {
		t.Run(name, func(t *testing.T) {
			// Act
			sp := split.Chunk(split.Group+"#00", []string{"a.test.ts"})

			// Assert
			argv, env := strings.Join(sp.Argv, " "), strings.Join(sp.Env, " ")
			if !strings.Contains(argv, "--execArgv=--import=file://"+dir+"/tools/test/runner/vitest/file-reads.mjs") {
				t.Errorf("argv %q does not load the recorder", argv)
			}
			if sp.Reads == "" || !strings.Contains(env, VitestReadsEnv+"="+sp.Reads) || !strings.Contains(env, VitestReadsRootEnv+"="+dir) {
				t.Errorf("Reads = %q, env %q, want the recorder told where to write and what is the checkout", sp.Reads, env)
			}
		})
	}
}
