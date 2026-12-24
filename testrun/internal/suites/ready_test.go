package suites

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"zettel/testrun/roster"
)

// readyRoster is one vitest package two suites run in, a script that reads its
// dependencies, a script with its own, and a Go module.
var readyRoster = []roster.Suite{
	{Name: "webapp", Kind: roster.Vitest, Path: "webapp", Reuse: &roster.Reuse{Generated: []string{"webapp/node_modules/", "webapp/.vite-cache/", "webapp/dist/"}}},
	{Name: "webapp-rules", Kind: roster.Vitest, Path: "webapp", Reuse: &roster.Reuse{Generated: []string{"webapp/.vite-cache/"}}},
	{Name: "honesty", Kind: roster.Script, NpmDeps: "webapp"},
	{Name: "grammar", Kind: roster.Script, NpmDeps: "grammar", Reuse: &roster.Reuse{Generated: []string{"grammar/.parse-cache/"}}},
	{Name: "daemon", Kind: roster.GoModule, Path: "daemon"},
}

// readyRepo is a checkout holding webapp/, whose ensure script runs BODY with
// the package's directory as its argument.
func readyRepo(t *testing.T, body string) string {
	t.Helper()
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "webapp"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(repo, "bin", "ensure-deps.sh"), "#!/bin/sh\n"+body+"\n", 0o755)
	return repo
}

func TestReadyEnsuresEachPackageOnceAndMakesTheCaches(t *testing.T) {
	// Arrange
	repo := readyRepo(t, `mkdir "$0.$(basename "$1")"`)

	// Act
	err := errors.Join(Ready(context.Background(), repo, readyRoster), MakeCaches(repo, readyRoster))

	// Assert
	if err != nil {
		t.Fatalf("making the checkout ready = %v; a package ensured twice fails its second mkdir", err)
	}
	for _, dir := range []string{"bin/ensure-deps.sh.webapp", "bin/ensure-deps.sh.grammar", "webapp/.vite-cache"} {
		if info, err := os.Stat(filepath.Join(repo, dir)); err != nil || !info.IsDir() {
			t.Errorf("%s was not made: %v", dir, err)
		}
	}
	for _, dir := range []string{"webapp/dist", "webapp/node_modules", "grammar"} {
		if _, err := os.Stat(filepath.Join(repo, dir)); !os.IsNotExist(err) {
			t.Errorf("%s was made (%v): only a cache may stand empty, and only in a package that is there", dir, err)
		}
	}
}

func TestMakeCachesLeavesACacheThatStands(t *testing.T) {
	// Arrange
	repo := readyRepo(t, "exit 0")
	write(t, filepath.Join(repo, "webapp", ".vite-cache", "module"), "kept", 0o644)

	// Act
	err := MakeCaches(repo, readyRoster)

	// Assert
	body, readErr := os.ReadFile(filepath.Join(repo, "webapp", ".vite-cache", "module"))
	if err != nil || readErr != nil || string(body) != "kept" {
		t.Fatalf("MakeCaches() = %v, and the cache holds %q (%v)", err, body, readErr)
	}
}

func TestReadyAnswersAnInstallThatFails(t *testing.T) {
	// Arrange
	repo := readyRepo(t, "echo registry down >&2; exit 1")

	// Act
	err := Ready(context.Background(), repo, readyRoster[:1])

	// Assert
	for _, want := range []string{"ensure the npm deps of " + filepath.Join(repo, "webapp"), "registry down"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Ready() = %v, want it to say %q", err, want)
		}
	}
}

func TestReadyKillsItsInstallsOnceItIsCut(t *testing.T) {
	// Arrange: a package whose install says it runs, then never ends.
	fifo := filepath.Join(t.TempDir(), "began")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	repo := readyRepo(t, `echo "$1" > "`+fifo+`"; exec /bin/sleep 300`)
	stopped := errors.New("the run was stopped")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	ended := make(chan error, 1)
	go func() { ended <- Ready(ctx, repo, readyRoster[:1]) }()
	if _, err := os.ReadFile(fifo); err != nil {
		t.Fatal(err)
	}

	// Act
	cancel(stopped)
	err := <-ended

	// Assert
	if !errors.Is(err, stopped) {
		t.Fatalf("Ready() = %v, want the cut's cause", err)
	}
}

func TestMakeCachesAnswersACacheItCannotMake(t *testing.T) {
	// Arrange: a package that takes no directory.
	repo := readyRepo(t, "exit 0")
	if err := os.Chmod(filepath.Join(repo, "webapp"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(repo, "webapp"), 0o755) })

	// Act
	err := MakeCaches(repo, readyRoster[:1])

	// Assert
	if want := "make the cache directory " + filepath.Join(repo, "webapp", ".vite-cache"); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("MakeCaches() = %v, want it to say %q", err, want)
	}
}

// TestEveryPackagePlanningEnsuresIsMadeReady holds npmPackages to the roster:
// the packages planning ensures are those of its vitest suites and NpmDeps.
func TestEveryPackagePlanningEnsuresIsMadeReady(t *testing.T) {
	// Act
	got := npmPackages("/r", roster.Suites)

	// Assert
	for _, want := range []string{"/r/webapp", "/r/agent-shim/claude/shim"} {
		if !slices.Contains(got, want) {
			t.Errorf("npmPackages() = %v, want %s among them", got, want)
		}
	}
}
