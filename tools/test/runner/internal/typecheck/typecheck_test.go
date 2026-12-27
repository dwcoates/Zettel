package typecheck

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type recordingLog struct{ infos, errs []string }

func (l *recordingLog) Infof(format string, args ...any) {
	l.infos = append(l.infos, fmt.Sprintf(format, args...))
}

func (l *recordingLog) Errorf(format string, args ...any) {
	l.errs = append(l.errs, fmt.Sprintf(format, args...))
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSeedPath(t *testing.T) {
	tests := []struct {
		name           string
		check          Check
		suite, version string
		want, wantErr  string
	}{
		{name: "a suite name", check: Types, suite: "webapp", version: "7.1.2", want: "/s/webapp-7.1.2.tsbuildinfo"},
		{name: "the lint's seed is its own", check: Lint, suite: "webapp", want: "/s/webapp.lint.json"},
		{name: "a path is refused", check: Types, suite: "../x", version: "7.1.2", wantErr: "no suite name"},
		{name: "an empty name is refused", check: Types, suite: "", version: "7.1.2", wantErr: "no suite name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := tt.check.SeedPath("/s", tt.suite, tt.version)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("SeedPath = %q, %v; want %q", got, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("SeedPath = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

// lockCompiler gives the package at pkg a lockfile naming its compiler at
// version. Nothing is installed: Run reads no node_modules.
func lockCompiler(t *testing.T, pkg, version string) {
	t.Helper()
	writeFile(t, filepath.Join(pkg, "package-lock.json"),
		fmt.Sprintf(`{"packages":{"node_modules/%s":{"version":%q}}}`, CompilerPackage, version))
}

func TestCompilerVersion(t *testing.T) {
	tests := []struct {
		name, lock, want, wantErr string
	}{
		{name: "a release", lock: `{"packages":{"node_modules/typescript-native":{"version":"7.1.2"}}}`, want: "7.1.2"},
		{name: "a prerelease", lock: `{"packages":{"node_modules/typescript-native":{"version":"7.2.0-dev.20261217.1"}}}`, want: "7.2.0-dev.20261217.1"},
		{name: "no lockfile", wantErr: "read the compiler's version"},
		{name: "a broken lockfile", lock: `{`, wantErr: "read the compiler's version from"},
		{name: "a lockfile with no compiler", lock: `{"packages":{"node_modules/typescript":{"version":"5.9.3"}}}`, wantErr: "names no typescript-native"},
		{name: "no version", lock: `{"packages":{"node_modules/typescript-native":{}}}`, wantErr: `version ""`},
		{name: "a version that is a path", lock: `{"packages":{"node_modules/typescript-native":{"version":"../7"}}}`, wantErr: `version "../7"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			pkg := t.TempDir()
			if tt.lock != "" {
				writeFile(t, filepath.Join(pkg, "package-lock.json"), tt.lock)
			}

			// Act
			got, err := CompilerVersion(pkg)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("CompilerVersion = %q, %v; want %q", got, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("CompilerVersion = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestSeed(t *testing.T) {
	tests := []struct {
		name       string
		local      string
		seed       string
		wantSeeded bool
		wantLocal  string
	}{
		{name: "no state of its own takes the seed", seed: "seed", wantSeeded: true, wantLocal: "seed"},
		{name: "its own state is kept", local: "own", seed: "seed", wantLocal: "own"},
		{name: "no seed leaves it without state", wantLocal: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			pkg, seeds := t.TempDir(), t.TempDir()
			seed := filepath.Join(seeds, "p.tsbuildinfo")
			if tt.local != "" {
				writeFile(t, Types.StatePath(pkg), tt.local)
			}
			if tt.seed != "" {
				writeFile(t, seed, tt.seed)
			}

			// Act
			seeded, err := Types.Seed(pkg, seed)

			// Assert
			if err != nil || seeded != tt.wantSeeded {
				t.Fatalf("Seed = %v, %v; want %v", seeded, err, tt.wantSeeded)
			}
			got, err := os.ReadFile(Types.StatePath(pkg))
			if tt.wantLocal == "" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the package has state %q, want none", got)
				}
				return
			}
			if string(got) != tt.wantLocal {
				t.Fatalf("the package's state = %q, want %q", got, tt.wantLocal)
			}
		})
	}
}

func TestPublishReplacesTheSeedWhole(t *testing.T) {
	// Arrange
	pkg, seeds := t.TempDir(), t.TempDir()
	seed := filepath.Join(seeds, "nested", "p.tsbuildinfo")
	writeFile(t, seed, "an older, longer seed")
	writeFile(t, Types.StatePath(pkg), "new")

	// Act
	err := Types.Publish(pkg, seed)

	// Assert
	if err != nil || readFile(t, seed) != "new" {
		t.Fatalf("Publish = %v, seed %q; want the package's state", err, readFile(t, seed))
	}
	entries, _ := os.ReadDir(filepath.Dir(seed))
	if len(entries) != 1 {
		t.Fatalf("the seed directory holds %d entries, want no temporary file left", len(entries))
	}
}

func TestPublishFailsWithoutState(t *testing.T) {
	// Act
	err := Types.Publish(t.TempDir(), filepath.Join(t.TempDir(), "p.tsbuildinfo"))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "open") {
		t.Fatalf("Publish = %v, want the missing state named", err)
	}
}

func TestRun(t *testing.T) {
	tests := []struct {
		name        string
		seed        string
		typecheck   error
		wantErr     string
		wantSeed    string
		wantSeeded  bool
		wantPublish bool
	}{
		{name: "a passing typecheck seeded from the host publishes its state", seed: "old", wantSeed: "after", wantSeeded: true, wantPublish: true},
		{name: "a passing typecheck with no seed publishes its state", wantSeed: "after", wantPublish: true},
		{name: "a failing typecheck publishes nothing", seed: "old", typecheck: errors.New("exit status 2"), wantErr: "exit status 2", wantSeed: "old", wantSeeded: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			pkg, seeds := t.TempDir(), t.TempDir()
			lockCompiler(t, pkg, "7.1.2")
			seed := filepath.Join(seeds, "p-7.1.2.tsbuildinfo")
			if tt.seed != "" {
				writeFile(t, seed, tt.seed)
			}
			var sawSeed string
			typecheck := func() error {
				if b, err := os.ReadFile(Types.StatePath(pkg)); err == nil {
					sawSeed = string(b)
				}
				writeFile(t, Types.StatePath(pkg), "after")
				return tt.typecheck
			}
			log := &recordingLog{}

			// Act
			err := Types.Run(pkg, "p", seeds, typecheck, log)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Run = %v, want %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tt.wantSeeded && sawSeed != tt.seed {
				t.Fatalf("the typecheck started from %q, want the seed %q", sawSeed, tt.seed)
			}
			if got, _ := os.ReadFile(seed); string(got) != tt.wantSeed {
				t.Fatalf("seed = %q, want %q", got, tt.wantSeed)
			}
			published := strings.Contains(strings.Join(log.infos, "\n"), "published")
			if published != tt.wantPublish {
				t.Fatalf("log = %q, want published %v", log.infos, tt.wantPublish)
			}
		})
	}
}

func TestRunRefusesASuiteNameNoSeedCanBeKeptUnder(t *testing.T) {
	// Arrange
	ran := false
	pkg := t.TempDir()
	lockCompiler(t, pkg, "7.1.2")

	// Act
	err := Types.Run(pkg, "../p", t.TempDir(), func() error { ran = true; return nil }, &recordingLog{})

	// Assert
	if err == nil || ran {
		t.Fatalf("Run = %v (typecheck ran %v), want a refusal before the typecheck", err, ran)
	}
}

func TestRunFailsWithoutALockedCompiler(t *testing.T) {
	// Arrange
	ran := false

	// Act
	err := Types.Run(t.TempDir(), "p", t.TempDir(), func() error { ran = true; return nil }, &recordingLog{})

	// Assert
	if err == nil || ran || !strings.Contains(err.Error(), "package-lock.json") {
		t.Fatalf("Run = %v (typecheck ran %v), want the missing lockfile refused before the typecheck", err, ran)
	}
}

// TestRunNamesTheSeedByTheLockfileWhateverIsInstalled pins the order a deploy
// runs in: node_modules still holds the last lockfile's tree when Run starts,
// and the command installs the new one.
func TestRunNamesTheSeedByTheLockfileWhateverIsInstalled(t *testing.T) {
	// Arrange
	pkg, seeds := t.TempDir(), t.TempDir()
	lockCompiler(t, pkg, "7.1.2")
	installed := filepath.Join(pkg, "node_modules", CompilerPackage, "package.json")
	writeFile(t, installed, `{"version":"7.1.1"}`)
	build := func() error {
		writeFile(t, installed, `{"version":"7.1.2"}`)
		writeFile(t, Types.StatePath(pkg), "written by 7.1.2")
		return nil
	}

	// Act
	err := Types.Run(pkg, "p", seeds, build, &recordingLog{})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(seeds, "p-7.1.2.tsbuildinfo")); got != "written by 7.1.2" {
		t.Fatalf("the locked version's seed = %q, want the state its compiler wrote", got)
	}
	if _, err := os.Stat(filepath.Join(seeds, "p-7.1.1.tsbuildinfo")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat of the replaced version's seed = %v, want none published", err)
	}
}

func TestRunLeavesAnotherCompilersSeedAlone(t *testing.T) {
	// Arrange
	pkg, seeds := t.TempDir(), t.TempDir()
	lockCompiler(t, pkg, "7.1.2")
	other := filepath.Join(seeds, "p-7.1.3.tsbuildinfo")
	writeFile(t, other, "another version's")
	sawState := false
	typecheck := func() error {
		_, err := os.Stat(Types.StatePath(pkg))
		sawState = err == nil
		writeFile(t, Types.StatePath(pkg), "after")
		return nil
	}

	// Act
	err := Types.Run(pkg, "p", seeds, typecheck, &recordingLog{})

	// Assert
	if err != nil || sawState {
		t.Fatalf("Run = %v, started from a state %v; want no state from another version's seed", err, sawState)
	}
	if got := readFile(t, other); got != "another version's" {
		t.Fatalf("the other version's seed = %q, want it untouched", got)
	}
}

// TestEveryTypecheckKeepsItsStateWhereSeedReadsIt pins that every TypeScript
// package the roster typechecks runs the same incremental typecheck, its
// state where Types reads it and its declarations under CacheDir, and that git
// ignores CacheDir there.
func TestEveryTypecheckKeepsItsStateWhereSeedReadsIt(t *testing.T) {
	const want = "node node_modules/" + CompilerPackage + "/bin/tsc -p tsconfig.json%s --noEmit false --declaration --emitDeclarationOnly --outDir " + CacheDir + "/declarations --incremental --tsBuildInfoFile " + CacheDir + "/" + BuildInfoFile
	// The webapp's program reaches the bindings beside it, so its root is
	// named for the declarations to land under CacheDir; the shim's
	// tsconfig.json names its own.
	for pkg, root := range map[string]string{"src/webapp": " --rootDir ../..", "src/shim/claude": ""} {
		// Arrange
		want := fmt.Sprintf(want, root)
		dir := filepath.Join("..", "..", "..", "..", "..", pkg)
		var manifest struct {
			Scripts map[string]string `json:"scripts"`
		}

		// Act
		err := json.Unmarshal([]byte(readFile(t, filepath.Join(dir, "package.json"))), &manifest)

		// Assert
		if err != nil {
			t.Fatal(err)
		}
		if got := manifest.Scripts["typecheck"]; got != want {
			t.Errorf("%s's typecheck = %q, want %q", pkg, got, want)
		}
		if ignore := readFile(t, filepath.Join(dir, ".gitignore")); !strings.Contains("\n"+ignore, "\n"+CacheDir+"/\n") {
			t.Errorf("%s/.gitignore does not ignore %s/", pkg, CacheDir)
		}
	}
}

// TestTheWebappBuildStartsWithItsIncrementalTypecheck pins that the webapp's
// production build (tools/build/build-frontend.sh, under `testrun typecheck`) runs the
// same incremental typecheck as the gate, so the two share one seed.
func TestTheWebappBuildStartsWithItsIncrementalTypecheck(t *testing.T) {
	// Arrange
	var manifest struct {
		Scripts map[string]string `json:"scripts"`
	}

	// Act
	err := json.Unmarshal([]byte(readFile(t, filepath.Join("..", "..", "..", "..", "..", "src", "webapp", "package.json"))), &manifest)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := manifest.Scripts["build"]; !strings.HasPrefix(got, "npm run typecheck && ") {
		t.Fatalf("the webapp's build = %q, want it to start with its incremental typecheck", got)
	}
}

// TestTheLintKeepsItsStateWhereSeedReadsIt pins that the webapp's lint script
// writes its state at Lint's path, and that git and eslint ignore its directory.
func TestTheLintKeepsItsStateWhereSeedReadsIt(t *testing.T) {
	// Arrange
	webapp := filepath.Join("..", "..", "..", "..", "..", "src", "webapp")
	tests := []struct{ file, want string }{
		{"bin/lint.mjs", `export const STATE_FILE = "` + Lint.State + `";`},
		{"package.json", `"lint": "node bin/lint.mjs"`},
		{".gitignore", "\n" + LintCacheDir + "/\n"},
		{"eslint.config.js", `"` + LintCacheDir + `/**"`},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			// Act
			text := readFile(t, filepath.Join(webapp, tt.file))

			// Assert
			if !strings.Contains(text, tt.want) {
				t.Fatalf("webapp/%s does not hold %q", tt.file, tt.want)
			}
		})
	}
}

func TestTheLintsRecordsNameTheLint(t *testing.T) {
	// Arrange
	pkg, seeds := t.TempDir(), t.TempDir()
	log := &recordingLog{}

	// Act
	passed := Lint.Run(pkg, "p", seeds, func() error { writeFile(t, Lint.StatePath(pkg), "after"); return nil }, log)
	failed := Lint.Run(pkg, "p", seeds, func() error { return errors.New("exit status 1") }, log)

	// Assert
	if passed != nil || len(log.infos) != 1 || !strings.HasPrefix(log.infos[0], "lint p: published") {
		t.Fatalf("a passing lint = %v, log %q", passed, log.infos)
	}
	if failed == nil || failed.Error() != "lint p: exit status 1" {
		t.Fatalf("a failing lint = %v", failed)
	}
}
