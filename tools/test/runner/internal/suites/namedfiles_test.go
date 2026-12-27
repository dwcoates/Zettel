package suites

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeVitest stands in for a package's vitest/node: its command knows --maxWorkers
// alone, and it prints what the starter hands startVitest, and the list a project
// holds once the plugins had it.
const fakeVitest = `
export const createCLI = () => ({
  parse([, , ...argv], { run }) {
    if (run !== false) throw new Error("the command was run");
    this.matchedCommand = {
      checkUnknownOptions() {
        for (const a of argv) if (a.startsWith("--") && !a.startsWith("--maxWorkers=")) throw new Error("Unknown option " + a);
      },
      checkOptionValue() {
        if (argv.includes("--maxWorkers=")) throw new Error("--maxWorkers has no value");
      },
    };
  },
});
export const parseCLI = ([program, ...argv]) => ({ filter: argv.filter((a) => a.endsWith(".ts")), options: { program, argv } });
export async function startVitest(filter, options, overrides) {
  const project = {};
  for (const plugin of overrides.plugins) plugin.configureVitest({ project });
  console.log(JSON.stringify({ filter, options, files: project.testFilesList }));
  return { exit: async () => console.log("exited") };
}
`

// startNamed runs tools/test/runner/vitest/named-files.mjs with ARGS in a package whose
// vitest is fakeVitest, answering what it printed with the package spelled "PKG".
func startNamed(t *testing.T, args ...string) (string, error) {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "package.json"), "{}", 0o644)
	vitest := filepath.Join(dir, "node_modules", "vitest")
	write(t, filepath.Join(vitest, "package.json"), `{"exports":{"./node":"./node.mjs"}}`, 0o644)
	write(t, filepath.Join(vitest, "node.mjs"), fakeVitest, 0o644)
	argv := vitestRunArgv(repo, args...)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return strings.ReplaceAll(string(out), dir, "PKG"), err
}

func TestTheStarterHandsVitestExactlyTheFilesItIsNamed(t *testing.T) {
	// Act
	out, err := startNamed(t, "--maxWorkers=1", "test/a.test.ts", "test/deep/b.test.ts")

	// Assert: the config is loaded without esbuild, which lists directories.
	want := `{"filter":["test/a.test.ts","test/deep/b.test.ts"],` +
		`"options":{"program":"vitest","argv":["run","--maxWorkers=1","test/a.test.ts","test/deep/b.test.ts"],"configLoader":"runner"},` +
		`"files":["PKG/test/a.test.ts","PKG/test/deep/b.test.ts"]}` + "\nexited\n"
	if err != nil || out != want {
		t.Fatalf("the starter printed (%v)\n%s\nwant\n%s", err, out, want)
	}
}

func TestTheStarterRefuses(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "a run with no file named", args: []string{"--maxWorkers=1"}, want: "no test file is named"},
		{name: "an option vitest does not know", args: []string{"--renamed", "test/a.test.ts"}, want: "Unknown option --renamed"},
		{name: "an option with no value", args: []string{"--maxWorkers=", "test/a.test.ts"}, want: "--maxWorkers has no value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			out, err := startNamed(t, tt.args...)

			// Assert
			if err == nil || !strings.Contains(out, tt.want) || strings.Contains(out, "exited") {
				t.Fatalf("the starter answered %v:\n%s\nwant it to refuse with %q", err, out, tt.want)
			}
		})
	}
}
