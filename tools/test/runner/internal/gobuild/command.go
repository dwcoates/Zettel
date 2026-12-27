package gobuild

import (
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"zettel/testrun/internal/command"
)

// Logger is where the commands below say what they did.
type Logger = interface {
	Infof(format string, args ...any)
	Errorf(format string, args ...any)
}

// BuildCommand is `testrun build-tests`, a Go module's one build unit : every
// unit-test binary of the module, built by one `go test` command.
func BuildCommand(log Logger, argv []string) int {
	o, err := ParseBuildArgs(argv)
	if err != nil {
		log.Errorf("build-tests: %v", err)
		return 2
	}
	self, err := os.Executable()
	if err != nil {
		log.Errorf("build-tests: resolve the testrun binary: %v", err)
		return 1
	}
	o.Self = self
	res, err := Build(o, execGoTest)
	if err != nil {
		log.Errorf("build-tests of %d packages in %s: %v", len(o.Packages), o.Module, err)
		return 1
	}
	log.Infof("build-tests: built %d of %d test binaries in %s", len(res.Built), len(o.Packages), o.Module)
	for _, rel := range slices.Sorted(maps.Keys(res.Failed)) {
		log.Errorf("build-tests: %s did not compile; its test units fail with this output:\n%s", rel, res.Failed[rel])
	}
	return 0
}

// execGoTest is GoTest over the real go command. A package that did
// not compile exits go test 1; the -json stream says which, and
// Build judges the rest.
func execGoTest(dir string, args, env []string) ([]byte, []byte, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	stdout, stderr, _, err := command.Verdict(cmd)
	return stdout, stderr, err
}

// StashCommand is the module build's -exec (Stash): `testrun
// stash-test -module DIR -bindir DIR BINARY ARGS...`, run in the package's
// directory.
func StashCommand(log Logger, argv []string) int {
	if len(argv) < 5 || argv[0] != "-module" || argv[2] != "-bindir" {
		log.Errorf("stash-test: usage: stash-test -module DIR -bindir DIR BINARY [ARGS...], got %q", argv)
		return 2
	}
	cwd, err := os.Getwd()
	if err != nil {
		log.Errorf("stash-test: read the working directory: %v", err)
		return 1
	}
	if err := Stash(argv[1], argv[3], cwd, argv[4]); err != nil {
		log.Errorf("stash-test of %s in %s: %v", argv[4], cwd, err)
		return 1
	}
	return 0
}

// ExecCommand is a Go test unit's command (ExecTest): `testrun
// exec-test BINARY ARGS...`.
func ExecCommand(log Logger, argv []string) int {
	if len(argv) < 1 {
		log.Errorf("exec-test: usage: exec-test BINARY [ARGS...]")
		return 2
	}
	// The termination signals are the binary's to act on: this process
	// forwards them and outlives it (ExecTest). SIGQUIT is caught
	// too, so the runner's kill of the unit's group makes the binary dump its
	// goroutines, not this process.
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT)
	code, err := ExecTest(argv[0], argv[1:], os.Stdout, os.Stderr, time.Now, signals)
	if err != nil {
		log.Errorf("exec-test %s: %v", argv[0], err)
		return 1
	}
	return code
}

// CheckCommand is the unit of a package whose test files hold no test
// (Check): compiling them is its whole check.
func CheckCommand(log Logger, argv []string) int {
	if len(argv) != 1 {
		log.Errorf("check-test: usage: check-test BINARY, got %q", argv)
		return 2
	}
	if err := Check(argv[0], os.Stdout); err != nil {
		log.Errorf("check-test %s: %v", argv[0], err)
		return 1
	}
	return 0
}
