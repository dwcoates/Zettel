package reuse

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zettel/logging/clock"
	"zettel/logging/clock/clocktest"
	"zettel/testrun/internal/command"
	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/scripttest"
)

// writeTool puts an executable file named name in dir.
func writeTool(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// toolsDir is a directory holding every tool readToolchain asks for on
// darwin, but for those named in without.
func toolsDir(t *testing.T, without ...string) string {
	t.Helper()
	dir := t.TempDir()
	skip := map[string]bool{}
	for _, name := range without {
		skip[name] = true
	}
	for _, name := range append([]string{"go"}, toolNames()...) {
		if !skip[name] {
			writeTool(t, dir, name)
		}
	}
	return dir
}

func toolNames() []string {
	var out []string
	for _, h := range hostTools {
		out = append(out, h.name)
	}
	return out
}

// versions is a toolRunner answering each tool's version from v, else "1".
func versions(v map[string]string) toolRunner {
	return func(path string, args ...string) (string, error) {
		if args[0] == "env" {
			return "go1\ndarwin\narm64\n", nil
		}
		if out, ok := v[filepath.Base(path)]; ok {
			return out, nil
		}
		return "1\n", nil
	}
}

// freshCache is a version cache with nothing recorded, on a platform with no
// stubs.
func freshCache(t *testing.T) versionCache {
	t.Helper()
	return versionCache{dir: filepath.Join(t.TempDir(), versionCacheDir), getenv: func(string) string { return "" }}
}

// counted is a toolRunner answering "v1", counting how often it was asked.
func counted(asked *int) toolRunner {
	return func(string, ...string) (string, error) {
		*asked++
		return "v1\n", nil
	}
}

var nodeTool = hostTool{name: "node", version: []string{"--version"}}

func toolchainKey(t *testing.T, path string, run toolRunner) string {
	t.Helper()
	tools, err := readToolchain("darwin", path, run, freshCache(t))
	if err != nil {
		t.Fatal(err)
	}
	k, err := ComputeKey(t.TempDir(), confine.NewInputSet(), Facts{Suite: "s", Toolchain: tools})
	if err != nil {
		t.Fatal(err)
	}
	return k.Digest
}

func TestReadToolchainHoldsEveryToolsPathAndVersion(t *testing.T) {
	// Arrange
	dir := toolsDir(t)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := readToolchain("darwin", dir, versions(map[string]string{"jq": "jq-9\n"}), freshCache(t))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"go": filepath.Join(real, "go") + " go1", "goos": "darwin", "goarch": "arm64",
		"jq": filepath.Join(real, "jq") + " jq-9", "gofmt": filepath.Join(real, "gofmt"),
	}
	for name, v := range want {
		if got[name] != v {
			t.Errorf("%s = %q, want %q", name, got[name], v)
		}
	}
	for _, name := range toolNames() {
		if got[name] == "" {
			t.Errorf("the toolchain does not hold %s", name)
		}
	}
}

func TestAChangedToolChangesTheKey(t *testing.T) {
	dir, elsewhere := toolsDir(t), t.TempDir()
	moved := writeTool(t, elsewhere, "node")
	before := toolchainKey(t, dir, versions(nil))
	tests := []struct {
		name string
		key  func(t *testing.T) string
	}{
		{"another version", func(t *testing.T) string {
			return toolchainKey(t, dir, versions(map[string]string{"node": "2\n"}))
		}},
		{"another macOS SDK", func(t *testing.T) string {
			return toolchainKey(t, dir, versions(map[string]string{"xcrun": "26A1\n"}))
		}},
		{"another location", func(t *testing.T) string {
			return toolchainKey(t, elsewhere+string(filepath.ListSeparator)+dir, versions(nil))
		}},
		{"a link retargeted", func(t *testing.T) string {
			linked := t.TempDir()
			if err := os.Symlink(moved, filepath.Join(linked, "node")); err != nil {
				t.Fatal(err)
			}
			return toolchainKey(t, linked+string(filepath.ListSeparator)+dir, versions(nil))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			after := tt.key(t)

			// Assert
			if after == before {
				t.Fatal("the key did not change")
			}
		})
	}
}

func TestReadToolchainNamesAMissingTool(t *testing.T) {
	for _, tool := range []string{"go", "gofmt", "node", "emacs", "shellcheck"} {
		t.Run(tool, func(t *testing.T) {
			// Arrange
			dir := toolsDir(t, tool)

			// Act
			_, err := readToolchain("darwin", dir, versions(nil), freshCache(t))

			// Assert
			if err == nil || !strings.Contains(err.Error(), `the tool "`+tool+`" is not on the runner's PATH`) {
				t.Fatalf("readToolchain err = %v, want it to name %s", err, tool)
			}
		})
	}
}

func TestReadToolchainAsksForNoDarwinToolElsewhere(t *testing.T) {
	// Arrange
	dir := toolsDir(t, "swift", "swiftc", "xcrun", "sw_vers")

	// Act
	_, err := readToolchain("linux", dir, versions(nil), freshCache(t))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
}

func TestReadToolchainRefusesAToolThatPrintsNoVersion(t *testing.T) {
	// Act
	_, err := readToolchain("darwin", toolsDir(t), versions(map[string]string{"jq": "\n"}), freshCache(t))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "jq --version printed no version") {
		t.Fatalf("readToolchain err = %v", err)
	}
}

func TestFindToolPassesOverWhatIsNotAnExecutableFile(t *testing.T) {
	// Arrange
	plain, sub, real := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(plain, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(sub, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := writeTool(t, real, "x")

	// Act
	got, err := findTool(strings.Join([]string{plain, sub, real}, string(filepath.ListSeparator)), "x")

	// Assert
	if err != nil || got.run != want {
		t.Fatalf("findTool = %+v, %v; want %s", got, err, want)
	}
}

func TestExecToolKillsACommandPastItsBound(t *testing.T) {
	// Arrange: the bound passes once the command runs.
	clk := clocktest.NewFake(t, time.Unix(0, 0))
	hangs := scripttest.Hangs(t, func() { clk.Advance(toolVersionBound) })

	// Act
	_, err := execTool(clk, toolVersionBound)("/bin/sh", "-c", hangs)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "did not answer within 15s") {
		t.Fatalf("execTool err = %v", err)
	}
}

// What started the run decides nothing: a tool's version text may hold what the
// locale chose ("Padraig" or "Pádraig").
func TestExecToolAsksInTheEnvironmentAUnitGets(t *testing.T) {
	tests := []struct {
		name, variable, inherited, want string
	}{
		{name: "the locale never reaches it", variable: "LANG", inherited: "en_US.UTF-8", want: "unset"},
		{name: "nor does the locale that overrides it", variable: "LC_ALL", inherited: "en_US.UTF-8", want: "unset"},
		{name: "a session's own setting does not", variable: "ZETTEL_SOME_SETTING", inherited: "1", want: "unset"},
		{name: "the home a unit is keyed on does", variable: "HOME", inherited: "/home/someone", want: "/home/someone"},
		{name: "the runner's own Go setting stands", variable: "GOENV", inherited: "/some/file", want: "off"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			t.Setenv(tt.variable, tt.inherited)

			// Act
			got, err := execTool(clock.System{}, toolVersionBound)("/bin/sh", "-c", "printf %s \"${"+tt.variable+":-unset}\"")

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("the tool read %s = %q, %v; want %q", tt.variable, got, err, tt.want)
			}
		})
	}
}

// The version cache locates what a stub runs from the environment the stub is
// asked in, or it would record one toolchain's version under another's files.
func TestTheVersionCacheReadsTheEnvironmentAToolIsAskedIn(t *testing.T) {
	for _, name := range []string{"DEVELOPER_DIR", "TOOLCHAINS", "HOME", "GOENV"} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			t.Setenv(name, "/inherited")
			asked, err := execTool(clock.System{}, toolVersionBound)("/bin/sh", "-c", "printf %s \"$"+name+"\"")
			if err != nil {
				t.Fatal(err)
			}

			// Act
			got := toolGetenv(name)

			// Assert
			if got != asked {
				t.Fatalf("the cache reads %s = %q, and the tool %q", name, got, asked)
			}
		})
	}
}

func TestAnUnchangedToolIsNotAskedItsVersionAgain(t *testing.T) {
	// Arrange
	dir, cache, asked := toolsDir(t), freshCache(t), 0
	first, err := toolFact(dir, nodeTool, counted(&asked), cache)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	again, err := toolFact(dir, nodeTool, counted(&asked), cache)

	// Assert
	if err != nil || again != first || asked != 1 {
		t.Fatalf("toolFact = %q, %v after %d asks; want %q after 1", again, err, asked, first)
	}
}

func TestAChangedToolIsAskedItsVersionAgain(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, tool string)
	}{
		{"another size", func(t *testing.T, tool string) {
			if err := os.WriteFile(tool, []byte("#!/bin/sh\n#longer\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"replaced with the same size and modification time", func(t *testing.T, tool string) {
			info, err := os.Stat(tool)
			if err != nil {
				t.Fatal(err)
			}
			next := writeTool(t, t.TempDir(), "node")
			if err := os.Chtimes(next, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(next, tool); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir, cache, asked := toolsDir(t), freshCache(t), 0
			if _, err := toolFact(dir, nodeTool, counted(&asked), cache); err != nil {
				t.Fatal(err)
			}
			tt.change(t, filepath.Join(dir, "node"))

			// Act
			_, err := toolFact(dir, nodeTool, counted(&asked), cache)

			// Assert
			if err != nil || asked != 2 {
				t.Fatalf("asked %d times, %v; want 2", asked, err)
			}
		})
	}
}

func TestAStubIsAskedAgainOnceWhatItRunsChanges(t *testing.T) {
	tests := []struct {
		name string
		// changed is the file written between the two reads, under the root.
		changed string
		env     map[string]string
		want    int
	}{
		{name: "nothing changed", want: 1},
		{name: "the developer directory's program", changed: "Developer/usr/bin/node", want: 2},
		{name: "the toolchain's program", changed: "Developer/Toolchains/XcodeDefault.xctoolchain/usr/bin/node", want: 2},
		{name: "the developer directory's version", changed: "version.plist", want: 2},
		{name: "the system's version", changed: "SystemVersion.plist", want: 2},
		{name: "a named toolchain is asked every time", env: map[string]string{"TOOLCHAINS": "other"}, want: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir, root, asked := toolsDir(t), t.TempDir(), 0
			cache := freshCache(t)
			cache.getenv = func(name string) string { return tt.env[name] }
			cache.stubs = stubLayout{
				bin:      dir,
				selected: filepath.Join(root, "selected"),
				defaults: []string{filepath.Join(root, "Developer")},
				system:   filepath.Join(root, "SystemVersion.plist"),
			}
			if err := os.Mkdir(filepath.Join(root, "Developer"), 0o755); err != nil {
				t.Fatal(err)
			}
			if _, err := toolFact(dir, nodeTool, counted(&asked), cache); err != nil {
				t.Fatal(err)
			}
			if tt.changed != "" {
				p := filepath.Join(root, tt.changed)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("new"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			_, err := toolFact(dir, nodeTool, counted(&asked), cache)

			// Assert
			if err != nil || asked != tt.want {
				t.Fatalf("asked %d times, %v; want %d", asked, err, tt.want)
			}
		})
	}
}

// sdkTool is hostTools' own entry for the macOS SDK.
func sdkTool(t *testing.T) hostTool {
	t.Helper()
	for _, h := range hostTools {
		if h.sdk {
			return h
		}
	}
	t.Fatal("hostTools names no macOS SDK")
	return hostTool{}
}

// writeSDK writes the files that name and number the SDK at dir.
func writeSDK(t *testing.T, dir, build string) {
	t.Helper()
	for _, name := range []string{"SDKSettings.plist", "System/Library/CoreServices/SystemVersion.plist"} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(build), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// sdkCache is a fresh cache whose stubs stand in bin and run the developer
// directory it also answers.
func sdkCache(t *testing.T, bin string) (versionCache, string) {
	t.Helper()
	developer := filepath.Join(t.TempDir(), "Developer")
	if err := os.Mkdir(developer, 0o755); err != nil {
		t.Fatal(err)
	}
	cache := freshCache(t)
	cache.stubs = stubLayout{bin: bin, selected: developer + ".selected", defaults: []string{developer}, system: developer + ".system"}
	return cache, developer
}

// An SDK is updated with no program changed, so its own files decide whether
// its version is asked again.
func TestAChangedSDKIsAskedItsVersionAgain(t *testing.T) {
	const xcode, tools = "Platforms/MacOSX.platform/Developer/SDKs", "SDKs"
	tests := []struct {
		name   string
		dir    string
		change func(t *testing.T, sdks string)
		want   int
	}{
		{"nothing changed in Xcode", xcode, func(*testing.T, string) {}, 1},
		{"nothing changed in the command line tools", tools, func(*testing.T, string) {}, 1},
		{"Xcode's SDK updated in place", xcode, func(t *testing.T, sdks string) {
			writeSDK(t, filepath.Join(sdks, "MacOSX.sdk"), "26A100")
		}, 2},
		{"the command line tools' SDK updated in place", tools, func(t *testing.T, sdks string) {
			writeSDK(t, filepath.Join(sdks, "MacOSX.sdk"), "26A100")
		}, 2},
		{"a file that is no SDK added", xcode, func(t *testing.T, sdks string) {
			if err := os.WriteFile(filepath.Join(sdks, ".DS_Store"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}, 1},
		{"an SDK added", tools, func(t *testing.T, sdks string) {
			writeSDK(t, filepath.Join(sdks, "MacOSX27.sdk"), "26A100")
		}, 2},
		{"an SDK removed", tools, func(t *testing.T, sdks string) {
			if err := os.RemoveAll(filepath.Join(sdks, "MacOSX15.sdk")); err != nil {
				t.Fatal(err)
			}
		}, 2},
		{"a link to the SDK retargeted", tools, func(t *testing.T, sdks string) {
			link := filepath.Join(sdks, "MacOSX26.sdk")
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("MacOSX15.sdk", link); err != nil {
				t.Fatal(err)
			}
		}, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			bin, asked := toolsDir(t), 0
			cache, developer := sdkCache(t, bin)
			sdks := filepath.Join(developer, tt.dir)
			writeSDK(t, filepath.Join(sdks, "MacOSX.sdk"), "25C57")
			writeSDK(t, filepath.Join(sdks, "MacOSX15.sdk"), "24A1")
			if err := os.Symlink("MacOSX.sdk", filepath.Join(sdks, "MacOSX26.sdk")); err != nil {
				t.Fatal(err)
			}
			if _, err := toolFact(bin, sdkTool(t), counted(&asked), cache); err != nil {
				t.Fatal(err)
			}
			tt.change(t, sdks)

			// Act
			_, err := toolFact(bin, sdkTool(t), counted(&asked), cache)

			// Assert
			if err != nil || asked != tt.want {
				t.Fatalf("asked %d times, %v; want %d", asked, err, tt.want)
			}
		})
	}
}

func TestAnSDKAskedOfNoStubIsAskedEveryTime(t *testing.T) {
	// Arrange: a platform with no stubs, so no SDK is located.
	dir, cache, asked := toolsDir(t), freshCache(t), 0
	if _, err := toolFact(dir, sdkTool(t), counted(&asked), cache); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := toolFact(dir, sdkTool(t), counted(&asked), cache)

	// Assert
	if err != nil || asked != 2 {
		t.Fatalf("asked %d times, %v; want 2", asked, err)
	}
}

func TestSDKsThatCannotBeListedFailTheirVersion(t *testing.T) {
	// Arrange: a file stands where the SDKs' directory belongs.
	bin, asked := toolsDir(t), 0
	cache, developer := sdkCache(t, bin)
	if err := os.WriteFile(filepath.Join(developer, "SDKs"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := toolFact(bin, sdkTool(t), counted(&asked), cache)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "reuse: identify xcrun: list the macOS SDKs") || asked != 0 {
		t.Fatalf("toolFact err = %v after %d asks", err, asked)
	}
}

func TestDeveloperDirIsChosenAsXcrunChoosesIt(t *testing.T) {
	root := t.TempDir()
	selected, fallback := filepath.Join(root, "selected"), filepath.Join(root, "fallback")
	if err := os.Symlink("/picked", selected); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(fallback, 0o755); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "missing")
	tests := []struct {
		name  string
		env   string
		stubs stubLayout
		want  string
	}{
		{"the environment's", "/env", stubLayout{selected: selected, defaults: []string{fallback}}, "/env"},
		{"the selected one", "", stubLayout{selected: selected, defaults: []string{fallback}}, "/picked"},
		{"the first default that exists", "", stubLayout{selected: missing, defaults: []string{missing, fallback}}, fallback},
		{"none", "", stubLayout{selected: missing, defaults: []string{missing}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			cache := versionCache{stubs: tt.stubs, getenv: func(string) string { return tt.env }}

			// Act
			got, err := cache.developerDir()

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("developerDir = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestAToolThatDoesNotAnswerIsTheNamedFailure(t *testing.T) {
	// Arrange
	dir, cache := toolsDir(t), freshCache(t)
	silent := func(path string, args ...string) (string, error) {
		return "", &command.Unanswered{Line: command.Line(path, args), Bound: toolVersionBound, Cause: context.DeadlineExceeded}
	}

	// Act
	_, err := toolFact(dir, nodeTool, silent, cache)

	// Assert
	node := filepath.Join(dir, "node")
	want := "reuse: node --version: waiting for " + node + " to print its version, asked because no version of it was recorded: " +
		node + " --version did not answer within 15s: context deadline exceeded"
	if err == nil || err.Error() != want {
		t.Fatalf("toolFact err = %v, want %s", err, want)
	}
	if _, err := os.Stat(filepath.Join(cache.dir, "node.json")); !os.IsNotExist(err) {
		t.Fatalf("a version was recorded for a tool that did not answer: %v", err)
	}
}

func TestACorruptRecordedVersionFailsNamingItsFile(t *testing.T) {
	// Arrange
	dir, cache, asked := toolsDir(t), freshCache(t), 0
	if err := os.MkdirAll(cache.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(cache.dir, "node.json")
	if err := os.WriteFile(file, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := toolFact(dir, nodeTool, counted(&asked), cache)

	// Assert
	if err == nil || !strings.Contains(err.Error(), file+" is not a recorded version") || asked != 0 {
		t.Fatalf("toolFact err = %v after %d asks", err, asked)
	}
}

func TestAVersionRecordedFromAnotherEnvironmentIsAskedAgain(t *testing.T) {
	// Arrange: the record of a runner that asked in the environment that
	// started it, whose identity did not say how the tool was asked.
	dir, cache, asked := toolsDir(t), freshCache(t), 0
	found, err := findTool(dir, "node")
	if err != nil {
		t.Fatal(err)
	}
	identity, _, err := cache.identity(nodeTool, found)
	if err != nil {
		t.Fatal(err)
	}
	before, ok := strings.CutPrefix(identity, askedInUnitEnv+"\n")
	if !ok {
		t.Fatalf("identity %q does not say how the tool was asked", identity)
	}
	data, err := json.Marshal(versionRecord{Identity: before, Printed: "v1 by the locale"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cache.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache.dir, "node.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := toolFact(dir, nodeTool, counted(&asked), cache)

	// Assert
	if err != nil || asked != 1 || strings.Contains(got, "by the locale") {
		t.Fatalf("toolFact = %q, %v after %d asks; want a fresh answer", got, err, asked)
	}
}
