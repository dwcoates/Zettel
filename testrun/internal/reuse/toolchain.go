package reuse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"zettel/logging/clock"
	"zettel/testrun/internal/atomicfile"
	"zettel/testrun/internal/command"
	"zettel/testrun/internal/confine"
	"zettel/testrun/roster"
)

// hostTool is one program the suites run, whose path and version are part of
// every key.
type hostTool struct {
	name string
	// version is the arguments that make the tool print its version; nil is a
	// tool that has no such flag, keyed by its resolved path alone.
	version []string
	// darwin marks a tool only macOS has.
	darwin bool
	// sdk marks a tool whose version is that of a macOS SDK, which an update can
	// replace with no program changed (versionCache.sdkFiles).
	sdk bool
}

// hostTools are the tools the suites run. go is read apart (`go env`), and
// sw_vers stands for every program of the system's own directories that
// prints no version of its own (sed, plutil, codesign, ...): those change
// only with the system's build.
//
// A SUITE THAT STARTS RUNNING A NEW TOOL ADDS IT HERE, or an upgrade of that
// tool reuses a pass made with the old one.
var hostTools = []hostTool{
	{name: "gofmt"}, // ships with go, whose version is keyed
	{name: "node", version: []string{"--version"}},
	{name: "npm", version: []string{"--version"}},
	{name: "npx", version: []string{"--version"}},
	{name: "emacs", version: []string{"--version"}},
	{name: "bash", version: []string{"--version"}},
	{name: "git", version: []string{"--version"}},
	{name: "make", version: []string{"--version"}},
	{name: "clang", version: []string{"--version"}},
	{name: "swift", version: []string{"--version"}, darwin: true},
	{name: "swiftc", version: []string{"--version"}, darwin: true},
	// The SDK every swift, swiftc and clang build compiles against.
	{name: "xcrun", version: []string{"--sdk", "macosx", "--show-sdk-build-version"}, darwin: true, sdk: true},
	{name: "shellcheck", version: []string{"--version"}},
	{name: "protoc", version: []string{"--version"}},
	{name: "protoc-gen-go", version: []string{"--version"}},
	{name: "protoc-gen-connect-go", version: []string{"--version"}},
	{name: "jq", version: []string{"--version"}},
	{name: "python3", version: []string{"--version"}},
	{name: "perl", version: []string{"--version"}},
	{name: "awk", version: []string{"--version"}},
	{name: "sqlite3", version: []string{"--version"}},
	{name: "curl", version: []string{"--version"}},
	{name: "timeout", version: []string{"--version"}},
	{name: "sw_vers", version: []string{"-buildVersion"}, darwin: true},
}

// toolVersionBound bounds one version command, asked only when the tool's
// files changed since its version was last recorded (versionCache). MEASURED
// 2026-12-24. All of hostTools at once, twelve times on a host at load 74 to
// 99, which merge gates and other workspaces' runs had it at: the slowest of
// each time took from 0.55s to 2.76s (emacs, swift, swiftc and npx). An Apple
// stub (swift, swiftc, xcrun, clang, make) is slower once nothing of its lookup
// is cached, as after an Xcode update: 4.9s at load 97. The bound is three times
// that.
const toolVersionBound = 15 * time.Second

// toolRunner runs a tool and answers its standard output.
type toolRunner func(path string, args ...string) (string, error)

// toolEnv is the environment a tool is asked its version in: a keyed unit's.
func toolEnv() []string { return confine.ConfinedEnv(os.Environ(), nil) }

// toolGetenv is os.Getenv over toolEnv. The version cache reads it, so the
// files it records a version under are those of the program that answered.
func toolGetenv(name string) string {
	for _, kv := range toolEnv() {
		if value, ok := strings.CutPrefix(kv, name+"="); ok {
			return value
		}
	}
	return ""
}

// execTool is a toolRunner over the real host, killing a command that has not
// answered within bound on clk. The tool runs in the environment a keyed unit gets
// (toolEnv), never the one that started the run, so what the key
// holds of it is what the units meet and every run on the host reads it alike.
//
// (2026-12-23: `timeout --version` spells its author "Padraig" or "Pádraig" by
// the locale, so a run started under one locale missed every pass recorded
// under the other. Four merge gates in eleven hours reran the whole of what they
// selected, 278 to 438 units each, over that one letter.)
func execTool(clk clock.Source, bound time.Duration) toolRunner {
	return func(path string, args ...string) (string, error) {
		ctx, cancel := clk.WithTimeout(context.Background(), bound)
		defer cancel()
		cmd := command.Bounded(ctx, path, args...)
		cmd.Env = toolEnv()
		out, err := cmd.Output()
		var printed []byte
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			printed = exit.Stderr
		}
		return string(out), command.Outcome(ctx, bound, command.Line(path, args), "", printed, err)
	}
}

// hostToolchain answers the tool versions every keyed suite is built and run
// with, once per run, as this process's PATH resolves them (the runner's own,
// UseCanonicalPath).
func hostToolchain(storeDir string) func(roster.Kind) (map[string]string, error) {
	var once sync.Once
	var tools map[string]string
	var toolsErr error
	return func(roster.Kind) (map[string]string, error) {
		once.Do(func() {
			cache := versionCache{dir: filepath.Join(storeDir, versionCacheDir), getenv: toolGetenv}
			if runtime.GOOS == "darwin" {
				cache.stubs = darwinStubs
			}
			tools, toolsErr = readToolchain(runtime.GOOS, os.Getenv("PATH"), execTool(clock.System{}, toolVersionBound), cache)
		})
		return tools, toolsErr
	}
}

// readToolchain is each tool's resolved path and version, and the Go
// toolchain's target. A tool path does not hold is an error naming it.
func readToolchain(goos, path string, run toolRunner, cache versionCache) (map[string]string, error) {
	goTool, err := findTool(path, "go")
	if err != nil {
		return nil, err
	}
	out, err := run(goTool.run, "env", "GOVERSION", "GOOS", "GOARCH")
	if err != nil {
		return nil, fmt.Errorf("reuse: go env: %w", err)
	}
	f := strings.Fields(out)
	if len(f) != 3 {
		return nil, fmt.Errorf("reuse: go env answered %q, want three values", out)
	}
	tools := map[string]string{"go": goTool.resolved + " " + f[0], "goos": f[1], "goarch": f[2]}

	var wanted []hostTool
	for _, t := range hostTools {
		if !t.darwin || goos == "darwin" {
			wanted = append(wanted, t)
		}
	}
	values, errs := make([]string, len(wanted)), make([]error, len(wanted))
	var wg sync.WaitGroup
	for i, t := range wanted {
		wg.Add(1)
		go func() {
			defer wg.Done()
			values[i], errs[i] = toolFact(path, t, run, cache)
		}()
	}
	wg.Wait()
	for i, t := range wanted {
		if errs[i] != nil {
			return nil, errs[i]
		}
		tools[t.name] = values[i]
	}
	return tools, nil
}

// toolFact is what the key holds about one tool.
func toolFact(path string, t hostTool, run toolRunner, cache versionCache) (string, error) {
	found, err := findTool(path, t.name)
	if err != nil {
		return "", err
	}
	if t.version == nil {
		return found.resolved, nil
	}
	version, err := cache.version(t, found, run)
	if err != nil {
		return "", err
	}
	return found.resolved + " " + version, nil
}

// THE VERSION IS ASKED ONLY WHEN THE TOOL CHANGED. Asking every tool on every
// run made a run depend on the slowest of them answering in time, and on a
// stalled host one did not (2026-12-23). So what a tool printed is recorded
// under the identity of the files that answer for it, and read back while
// that identity stands, with no program started.

// versionCacheDir is the directory of the pass store that holds the recorded
// versions, one file per tool. Its dot keeps it from ever being a suite's name.
const versionCacheDir = "tool.versions"

// versionCache is the host's record of what each tool printed as its version.
type versionCache struct {
	dir   string
	stubs stubLayout
	// getenv reads the environment the tools are asked in (toolGetenv).
	getenv func(string) string
}

// stubLayout is where the platform's stand-in programs and what they run are.
// macOS's /usr/bin holds stubs (swift, clang, make, python3, ...) whose own
// bytes never change with the toolchain they run, so their identity also
// covers the selected developer directory's files. The zero value is a
// platform with none.
type stubLayout struct {
	// bin is the directory the stubs stand in.
	bin string
	// selected is the link xcode-select points at the developer directory,
	// absent until one is selected.
	selected string
	// defaults are the developer directories used when none is selected, the
	// first that exists.
	defaults []string
	// system is the file an OS update rewrites.
	system string
}

var darwinStubs = stubLayout{
	bin:      "/usr/bin",
	selected: "/var/db/xcode_select_link",
	defaults: []string{"/Applications/Xcode.app/Contents/Developer", "/Library/Developer/CommandLineTools"},
	system:   "/System/Library/CoreServices/SystemVersion.plist",
}

// versionRecord is one tool's file in the cache.
type versionRecord struct {
	Identity string `json:"identity"`
	Printed  string `json:"printed"`
}

// version is what t prints as its version: the recorded answer while the
// tool's identity is the one it was recorded under, else asked of run and
// recorded. Only an answer is recorded.
func (c versionCache) version(t hostTool, found foundTool, run toolRunner) (string, error) {
	command := t.name + " " + strings.Join(t.version, " ")
	identity, stable, err := c.identity(t, found)
	if err != nil {
		return "", fmt.Errorf("reuse: identify %s: %w", t.name, err)
	}
	file := filepath.Join(c.dir, t.name+".json")
	why := "its files cannot all be identified, so it is asked on every run"
	if stable {
		data, err := os.ReadFile(file)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			why = "no version of it was recorded"
		case err != nil:
			return "", fmt.Errorf("reuse: read %s's recorded version: %w", t.name, err)
		default:
			var r versionRecord
			if err := json.Unmarshal(data, &r); err != nil {
				return "", fmt.Errorf("reuse: %s is not a recorded version: %w", file, err)
			}
			if r.Identity == identity && r.Printed != "" {
				return r.Printed, nil
			}
			why = "it changed since its version was recorded"
		}
	}
	out, err := run(found.run, t.version...)
	if err != nil {
		return "", fmt.Errorf("reuse: %s: waiting for %s to print its version, asked because %s: %w", command, found.run, why, err)
	}
	printed := strings.TrimSpace(out)
	if printed == "" {
		return "", fmt.Errorf("reuse: %s printed no version", command)
	}
	if !stable {
		return printed, nil
	}
	data, err := json.Marshal(versionRecord{Identity: identity, Printed: printed})
	if err != nil {
		return "", fmt.Errorf("reuse: encode %s's version: %w", t.name, err)
	}
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return "", fmt.Errorf("reuse: record %s's version: %w", t.name, err)
	}
	if err := atomicfile.Replace(file, t.name+".*.tmp", data); err != nil {
		return "", fmt.Errorf("reuse: record %s's version: %w", t.name, err)
	}
	return printed, nil
}

// askedInUnitEnv opens every identity: the version was asked in a unit's
// environment (execTool). A version recorded before that was may hold what the
// locale of its run chose, so it is asked again.
const askedInUnitEnv = "asked in a unit's environment"

// identity describes the files that decide what found prints, and how it was
// asked. It is not stable, so nothing is recorded under it, where those files
// are not located here: a stub told to run a named toolchain (TOOLCHAINS), and
// an SDK asked of a program that is no stub.
func (c versionCache) identity(t hostTool, found foundTool) (string, bool, error) {
	self, err := pathIdentity(found.resolved)
	if err != nil {
		return "", false, err
	}
	parts := []string{askedInUnitEnv, found.run, strings.Join(t.version, " "), self}
	if c.stubs.bin == "" || filepath.Dir(found.run) != c.stubs.bin {
		return strings.Join(parts, "\n"), !t.sdk, nil
	}
	if c.getenv("TOOLCHAINS") != "" {
		return "", false, nil
	}
	developer, err := c.developerDir()
	if err != nil {
		return "", false, err
	}
	files := []string{c.stubs.system}
	if developer != "" {
		files = append(files,
			filepath.Join(developer, "usr", "bin", t.name),
			filepath.Join(developer, "Toolchains", "XcodeDefault.xctoolchain", "usr", "bin", t.name),
			// An Xcode update rewrites it beside the developer directory.
			filepath.Join(filepath.Dir(developer), "version.plist"),
		)
	}
	if t.sdk {
		sdks, err := sdkFiles(developer)
		if err != nil {
			return "", false, err
		}
		files = append(files, sdks...)
	}
	parts = append(parts, "developer "+developer)
	for _, f := range files {
		id, err := pathIdentity(f)
		if errors.Is(err, fs.ErrNotExist) {
			id = f + " absent"
		} else if err != nil {
			return "", false, err
		}
		parts = append(parts, id)
	}
	return strings.Join(parts, "\n"), true, nil
}

// sdkFiles are the files that name and number every macOS SDK the developer
// directory holds. xcrun chooses among all of them, so one added, removed or
// updated can change its answer. Xcode keeps them in its macOS platform, the
// command line tools in a directory of their own.
func sdkFiles(developer string) ([]string, error) {
	var files []string
	for _, dir := range []string{
		filepath.Join(developer, "Platforms", "MacOSX.platform", "Developer", "SDKs"),
		filepath.Join(developer, "SDKs"),
	} {
		sdks, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list the macOS SDKs: %w", err)
		}
		for _, sdk := range sdks {
			// An SDK is a directory or a link to one. Finder leaves a file here.
			if !sdk.IsDir() && sdk.Type()&fs.ModeSymlink == 0 {
				continue
			}
			files = append(files,
				filepath.Join(dir, sdk.Name(), "SDKSettings.plist"),
				filepath.Join(dir, sdk.Name(), "System", "Library", "CoreServices", "SystemVersion.plist"),
			)
		}
	}
	return files, nil
}

// developerDir is the directory the stubs run programs from, as xcrun chooses
// it: DEVELOPER_DIR, else the selected one, else the first default that
// exists, else none.
func (c versionCache) developerDir() (string, error) {
	if dir := c.getenv("DEVELOPER_DIR"); dir != "" {
		return dir, nil
	}
	dir, err := os.Readlink(c.stubs.selected)
	if err == nil {
		return dir, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read the selected developer directory: %w", err)
	}
	for _, d := range c.stubs.defaults {
		_, err := os.Stat(d)
		if err == nil {
			return d, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("look for the developer directory: %w", err)
		}
	}
	return "", nil
}

// pathIdentity is the file at path, links followed: its fileIdentity (size,
// modification time, mode, inode) and its change time, which moves though a
// rewrite preserved all of those.
func pathIdentity(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return "", &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	return fmt.Sprintf("%s %s %d.%d", path, fileIdentity(info), st.Ctim.Sec, st.Ctim.Nsec), nil
}

// foundTool is a tool as path holds it: the file to run (a shim acts on the
// name it is run by), and the file that name resolves to, which the key holds
// (a Homebrew link resolves into its versioned Cellar).
type foundTool struct{ run, resolved string }

// findTool is the first executable file named name in path's directories.
func findTool(path, name string) (foundTool, error) {
	for _, dir := range filepath.SplitList(path) {
		p := filepath.Join(dir, name)
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			continue
		}
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil {
			return foundTool{}, fmt.Errorf("reuse: resolve %s: %w", p, err)
		}
		return foundTool{run: p, resolved: resolved}, nil
	}
	return foundTool{}, fmt.Errorf("reuse: the tool %q is not on the runner's PATH (%s): the suites run it, so install it there (/zettel-install); the inherited PATH is never searched", name, path)
}
