// fakegit_test.go is the package's test harness: a SCRIPTED FAKE `git`,
// answered in process for most tests and by a real child for those about one.
//
// WHY NO REAL GIT. The tests never invoke the git binary — not once, not
// against a temp repository. What this package is responsible for is the
// CONVERSATION with git: the argument vector it builds, the environment it
// hands the child, and the answer it derives from what comes back. A fake lets
// every one of those be asserted exactly, including the ones a real repository
// makes awkward (an unreadable author date, a path with unusual bytes, a git
// that refuses a removal whose tree is gone anyway).
//
// HOW IT WORKS. Each invocation is recorded — argv, working directory and the
// FULL environment — and answered from a fixture table keyed by the argument
// vector (answerGit). Two harnesses run that ONE fake:
//
//   - newFakeGit answers in process, standing in for the client's runChild. A
//     process per call was nearly all this package's tests cost. Everything
//     above runChild (the scrub, `-C dir`, the classification, the records)
//     runs as in production.
//   - newFakeGitProcess answers as a real child, through the client's own
//     runChild. It is for a test about what only a process shows: a signal, a
//     cancellation, a pid, a duration, captured output, the environment and
//     directory a child really receives, and the fetch lock's helper. Its
//     `git` is a two-line shell script that execs THIS TEST BINARY back into
//     itself with GITCLIENT_FAKE_GIT=1; TestMain sees that and runs
//     fakeGitMain instead of the suite.
package gitclient

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
)

// The fake's channel to itself. None of these names is repository-selecting,
// so none is scrubbed and all of them reach the child.
const (
	fakeGitEnabled  = "GITCLIENT_FAKE_GIT"
	fakeGitStateDir = "GITCLIENT_FAKE_GIT_DIR"
)

// TestMain routes the process: the suite normally, the fake git when this
// binary was re-executed as one.
func TestMain(m *testing.M) {
	if os.Getenv(fakeGitEnabled) == "1" {
		fakeGitMain()
		return
	}
	os.Exit(m.Run())
}

// gitCall is one recorded invocation of the fake.
type gitCall struct {
	// Cwd is the working directory git was spawned in. It must NOT be the
	// repository directory: `-C dir` is the only selector.
	Cwd string `json:"cwd"`
	// Args is the whole argument vector, `-C dir` included.
	Args []string `json:"args"`
	// Env is the child's complete environment, as the scrub left it.
	Env []string `json:"env"`
	// Input is everything the child read on its standard input.
	Input string `json:"input"`
	// Pid is the fake's own process id. The script execs this binary, so it
	// is the pid the client spawned. An in-process fake's is made up.
	Pid int `json:"pid"`
}

// subject is the argument vector with the leading `-C dir` and the settings
// given for the one command (`-c key=value`) removed: the method's own git
// command, which is what fixtures and assertions key on.
func (c gitCall) subject() []string {
	_, _, subject := splitGlobals(c.Args)
	return subject
}

// settings are the settings the call was given for itself (`-c`).
func (c gitCall) settings() []string {
	_, settings, _ := splitGlobals(c.Args)
	return settings
}

// splitGlobals takes git's own leading options off ARGS: the `-C` directory and
// each `-c` setting.
func splitGlobals(args []string) (dir string, settings, subject []string) {
	if len(args) >= 2 && args[0] == "-C" {
		dir, args = args[1], args[2:]
	}
	for len(args) >= 2 && args[0] == "-c" {
		settings, args = append(settings, args[1]), args[2:]
	}
	return dir, settings, args
}

// dashCDir is the directory the call selected with `-C`.
func (c gitCall) dashCDir() string {
	if len(c.Args) >= 2 && c.Args[0] == "-C" {
		return c.Args[1]
	}
	return ""
}

// gitFixture is one scripted answer. The first fixture whose Match is a prefix
// of the call's subject wins; an empty Match matches anything. The fields only a
// real process can honor are those processOnly names.
type gitFixture struct {
	Match []string `json:"match"`
	// Dir, when set, restricts the fixture to calls whose `-C` directory is
	// exactly this. It is what lets one script answer two directories
	// differently — the repository-identity comparisons need that.
	Dir string `json:"dir"`
	// Input, when set, restricts the fixture to calls that read exactly this
	// on standard input. It tells apart the calls of one command that takes
	// what it works on there, such as the batches of a replay's merges.
	Input  string `json:"input"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
	Exit   int    `json:"exit"`
	// RemovePath, when set, is deleted before the fixture answers. It models
	// the one case a pure script cannot: a git that took the worktree away and
	// then reported a failure anyway.
	RemovePath string `json:"remove_path"`
	// RemovePaths are further paths deleted before the fixture answers, for a
	// git that emptied several entries of a tree before it failed.
	RemovePaths []string `json:"remove_paths"`
	// MakeDir, when set, is created (with its parents) before the fixture
	// answers. It models a writer of another process re-making a directory
	// while git runs: a log sink re-creating a removed tree's log directory.
	MakeDir string `json:"make_dir"`
	// MoveFrom and MoveTo, when set, rename MoveFrom to MoveTo before the
	// fixture answers: a `worktree move` that moved the tree.
	MoveFrom string `json:"move_from"`
	MoveTo   string `json:"move_to"`
	// Absent, when set, is a path that must not exist when the fixture runs:
	// the fake fails loudly (exit 120) if it does. It is how a test asserts
	// what stands on disk at the instant git is asked to act.
	Absent string `json:"absent"`
	// MakeAlso, when set, is a second directory made as MakeDir is: a marker a
	// later call's IfPresent fixture reads, outside a tree the test removes.
	MakeAlso string `json:"make_also"`
	// IfPresent, when set, restricts the fixture to calls made while that path
	// stands, so one script answers a call differently after git changed
	// something.
	IfPresent string `json:"if_present"`
	// BlockOnFifo, when set, is a named pipe the fake opens for reading and
	// then reads from, which never returns. It models a git STILL RUNNING when
	// the daemon's context ends — the case the cancellation classification is
	// about — and the pipe is the rendezvous rather than a sleep: the test's
	// open-for-write returns exactly when the child has opened its end, so the
	// test knows the process is live before it cancels.
	BlockOnFifo string `json:"block_on_fifo"`
	// KillSelfWith, when non-zero, is the signal the fake sends ITSELF instead
	// of answering. It models the one death this client cannot cause and must
	// still classify: a git ended by somebody else while the daemon's context
	// is perfectly alive.
	KillSelfWith int `json:"kill_self_with"`
	// HolderFifo, when set, makes the fake start a descendant that inherits
	// its stdout and stderr and lives until the test opens and closes the
	// named pipe, then answer and exit. It models a hook git ran leaving a
	// process behind that holds git's output open after git is gone
	// (2026-10-23: a `ps` stuck in the kernel).
	HolderFifo string `json:"holder_fifo"`
	// StoreCommits makes the fixture answer `hash-object --stdin-paths` as git
	// does: the id of the commit in each file named on standard input.
	StoreCommits bool `json:"store_commits"`
}

// ok is a fixture that succeeds with that stdout.
func ok(stdout string, match ...string) gitFixture {
	return gitFixture{Match: match, Stdout: stdout}
}

// movedAside is the `worktree move` a forced removal makes first, moving DIR
// to its asideDir.
func movedAside(dir string) gitFixture {
	return gitFixture{Match: []string{"worktree", "move"}, MoveFrom: dir, MoveTo: asideDir(dir)}
}

// fails is a fixture that exits nonzero with that stderr.
func fails(exit int, stderr string, match ...string) gitFixture {
	return gitFixture{Match: match, Stderr: stderr, Exit: exit}
}

// killedBy is a fixture whose git is killed by that signal, with the caller's
// context untouched — the wrong-victim death, not a cancellation.
func killedBy(sig syscall.Signal, match ...string) gitFixture {
	return gitFixture{Match: match, KillSelfWith: int(sig)}
}

// blocks is a fixture that hangs on that named pipe until the process is
// killed, which is how a test gets a git that is still running when the
// context ends.
func blocks(fifo string, match ...string) gitFixture {
	return gitFixture{Match: match, BlockOnFifo: fifo}
}

// leavesHolder is a fixture that answers stdout, leaving behind a descendant
// that holds git's output open until the test releases it through fifo.
func leavesHolder(fifo, stdout string, match ...string) gitFixture {
	return gitFixture{Match: match, Stdout: stdout, HolderFifo: fifo}
}

// newFifo makes a named pipe for the blocks fixture and returns its path.
func newFifo(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "block")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("making the rendezvous pipe: %v", err)
	}
	return path
}

// awaitOpen returns once the fake git has opened the pipe's read end, which is
// the proof the child process is live. It is a kernel rendezvous, not a wait
// on the clock: opening a fifo for writing blocks until a reader arrives.
func awaitOpen(t *testing.T, fifo string) {
	t.Helper()
	writer, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("meeting the fake git at the pipe: %v", err)
	}
	t.Cleanup(func() { writer.Close() })
}

// processOnly names the field of the fixture that only a real child can honor,
// or answers "" when the in-process fake can answer it whole.
func (f gitFixture) processOnly() string {
	switch {
	case f.BlockOnFifo != "":
		return "BlockOnFifo"
	case f.KillSelfWith != 0:
		return "KillSelfWith"
	case f.HolderFifo != "":
		return "HolderFifo"
	}
	return ""
}

// checkInProcess refuses fixtures the in-process fake cannot honor.
func checkInProcess(fixtures []gitFixture) error {
	for i, fixture := range fixtures {
		if field := fixture.processOnly(); field != "" {
			return fmt.Errorf("fixture %d (%v) sets %s, which only a real child can honor: use newFakeGitProcess", i, fixture.Match, field)
		}
	}
	return nil
}

// fakeGit is the harness handle a test asserts against.
type fakeGit struct {
	t *testing.T
	// dir holds a real child's fixtures and call log. It is empty for an
	// in-process fake, which keeps both in the fields below.
	dir string

	fixtures []gitFixture
	mu       sync.Mutex
	recorded []gitCall
}

// inProcessGit is the gitBinary of an in-process fake. No such executable
// exists, so a call that got past the fake could start nothing.
const inProcessGit = "gitclient-in-process-fake-git"

// firstFakePid is the first pid an in-process fake answers, above any pid a
// kernel hands out, so it can never name a live process.
const firstFakePid = 1 << 30

// installed is the in-process fake the test client's children go to, nil when
// they are started for real (newTestClient). No test here runs in parallel.
var installed *fakeGit

// install makes FAKE (nil for a real child) and BINARY what the client's git
// calls reach until the test ends.
func install(t *testing.T, fake *fakeGit, binary string) {
	t.Helper()
	previousFake, previousBinary := installed, gitBinary
	installed, gitBinary = fake, binary
	t.Cleanup(func() { installed, gitBinary = previousFake, previousBinary })
}

// newFakeGit scripts the client's git with these fixtures, answered in
// process, and leaves PATH holding no git at all. A call matching no fixture
// is a LOUD failure rather than a silent success, so a test can never pass on
// a command it did not intend.
func newFakeGit(t *testing.T, fixtures ...gitFixture) *fakeGit {
	t.Helper()
	if err := checkInProcess(fixtures); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	fake := &fakeGit{t: t, fixtures: fixtures}
	install(t, fake, inProcessGit)
	return fake
}

// runChild is the client's runChild answered in process: it records the call as
// the child would have received it and answers it from the fixtures.
func (f *fakeGit) runChild(ctx context.Context, spec childSpec) childEnd {
	if spec.exe != inProcessGit {
		f.t.Errorf("the in-process fake git was asked to run %q %v: a call through another executable needs newFakeGitProcess", spec.exe, spec.args)
		return childEnd{err: fmt.Errorf("fake git: %q is not the fake", spec.exe)}
	}
	// What keeps exec from starting a child keeps the fake from answering.
	if !filepath.IsAbs(spec.dir) {
		return childEnd{err: fmt.Errorf("fake git: %q is not an absolute directory to run in", spec.dir)}
	}
	if err := ctx.Err(); err != nil {
		return childEnd{err: err}
	}
	for _, value := range slices.Concat(spec.args, spec.env) {
		if strings.ContainsRune(value, 0) {
			return childEnd{err: fmt.Errorf("fake git: %q holds a NUL, which no process can be started with", value)}
		}
	}

	f.mu.Lock()
	pid := firstFakePid + len(f.recorded)
	f.recorded = append(f.recorded, gitCall{
		Cwd:  spec.dir,
		Args: slices.Clone(spec.args),
		// exec's own reading of the environment: of a variable bound twice,
		// the child receives the last binding alone.
		Env:   (&exec.Cmd{Env: spec.env}).Environ(),
		Input: spec.input,
		Pid:   pid,
	})
	f.mu.Unlock()

	finished := func() {}
	if spec.watch != nil {
		finished = spec.watch(pid, func() (int64, error) { return 0, nil })
	}
	answer := answerGit(f.fixtures, spec.args, spec.input)
	finished()
	return childEnd{stdout: answer.stdout, stderr: answer.stderr, exitCode: answer.exit, pid: pid}
}

// newFakeGitProcess is newFakeGit answered by a real child: it installs an
// executable fake as the client's git binary (gitBinary, the seam test builds
// of the daemon link the mocked git into), with a PATH that holds no git.
func newFakeGitProcess(t *testing.T, fixtures ...gitFixture) *fakeGit {
	t.Helper()

	dir := t.TempDir()
	encoded, err := json.Marshal(fixtures)
	if err != nil {
		t.Fatalf("encoding the fixtures: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fixtures.json"), encoded, 0o600); err != nil {
		t.Fatalf("writing the fixtures: %v", err)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("locating the test binary: %v", err)
	}
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("making the fake bin directory: %v", err)
	}
	script := fmt.Sprintf("#!/bin/sh\nexec %q \"$@\"\n", self)
	if err := os.WriteFile(filepath.Join(binDir, "git"), []byte(script), 0o755); err != nil {
		t.Fatalf("writing the fake git: %v", err)
	}

	// NO GIT ON PATH: the fake is reached through gitBinary alone, so every
	// test on it also proves the seam the daemon's test builds rely on.
	emptyPath := filepath.Join(dir, "empty-path")
	if err := os.MkdirAll(emptyPath, 0o755); err != nil {
		t.Fatalf("making the empty PATH directory: %v", err)
	}
	t.Setenv("PATH", emptyPath)
	install(t, nil, filepath.Join(binDir, "git"))
	t.Setenv(fakeGitEnabled, "1")
	t.Setenv(fakeGitStateDir, dir)
	// THE FAKE IS THIS TEST BINARY, so under `go test -cover` it is
	// instrumented too, and an instrumented binary run with no GOCOVERDIR
	// warns on its stderr at exit -- which the verbatim-stderr tests read as
	// git's own output. The fake's counters go to a directory of its own.
	coverDir := filepath.Join(dir, "cover")
	if err := os.MkdirAll(coverDir, 0o755); err != nil {
		t.Fatalf("making the fake's coverage directory: %v", err)
	}
	t.Setenv("GOCOVERDIR", coverDir)

	return &fakeGit{t: t, dir: dir}
}

// calls returns every invocation the fake recorded, in order.
func (f *fakeGit) calls() []gitCall {
	f.t.Helper()
	if f.dir == "" {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Clone(f.recorded)
	}
	raw, err := os.ReadFile(filepath.Join(f.dir, "calls.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		f.t.Fatalf("reading the recorded calls: %v", err)
	}
	var calls []gitCall
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		if line == "" {
			continue
		}
		var call gitCall
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			f.t.Fatalf("decoding a recorded call %q: %v", line, err)
		}
		calls = append(calls, call)
	}
	return calls
}

// call returns the nth recorded invocation, failing when there is none.
func (f *fakeGit) call(n int) gitCall {
	f.t.Helper()
	calls := f.calls()
	if n >= len(calls) {
		f.t.Fatalf("git was invoked %d times, want at least %d: %v", len(calls), n+1, subjects(calls))
	}
	return calls[n]
}

// only returns the single recorded invocation, failing when there was more or
// less than one.
func (f *fakeGit) only() gitCall {
	f.t.Helper()
	calls := f.calls()
	if len(calls) != 1 {
		f.t.Fatalf("git was invoked %d times, want exactly 1: %v", len(calls), subjects(calls))
	}
	return calls[0]
}

// find returns the first recorded invocation whose subject starts with prefix.
func (f *fakeGit) find(prefix ...string) (gitCall, bool) {
	f.t.Helper()
	for _, call := range f.calls() {
		if hasPrefix(call.subject(), prefix) {
			return call, true
		}
	}
	return gitCall{}, false
}

// assertNever fails when any recorded invocation starts with prefix. It is how
// a test asserts a command was NOT issued — that a conflicted merge was never
// aborted, that a branch was never deleted.
func (f *fakeGit) assertNever(prefix ...string) {
	f.t.Helper()
	if call, found := f.find(prefix...); found {
		f.t.Fatalf("git %v was issued and must not have been", call.subject())
	}
}

// assertSubject fails unless the nth invocation's subject is exactly want.
func (f *fakeGit) assertSubject(n int, want ...string) {
	f.t.Helper()
	got := f.call(n).subject()
	if !reflect.DeepEqual(got, want) {
		f.t.Fatalf("call %d subject = %v, want %v", n, got, want)
	}
}

// subjects renders every call's subject, for a failure message.
func subjects(calls []gitCall) [][]string {
	out := make([][]string, 0, len(calls))
	for _, call := range calls {
		out = append(out, call.subject())
	}
	return out
}

// hasPrefix reports whether args starts with prefix.
func hasPrefix(args, prefix []string) bool {
	if len(args) < len(prefix) {
		return false
	}
	for i, want := range prefix {
		if args[i] != want {
			return false
		}
	}
	return true
}

// envValues returns every binding of that variable in the recorded child
// environment.
func envValues(env []string, name string) []string {
	var found []string
	for _, entry := range env {
		if strings.HasPrefix(entry, name+"=") {
			found = append(found, entry)
		}
	}
	return found
}

// gitAnswer is what the fake says to one call.
type gitAnswer struct {
	stdout string
	stderr string
	exit   int
}

// fakeFault is the answer of a fake that could not do what its fixture says:
// exit 120, with the cause on stderr.
func fakeFault(err error) gitAnswer {
	return gitAnswer{stderr: fmt.Sprintf("fake git: %v\n", err), exit: 120}
}

// answerGit is the fake git itself, whichever harness runs it: it finds the
// fixture for the argument vector and the standard input, carries out its
// effects and answers.
func answerGit(fixtures []gitFixture, args []string, input string) gitAnswer {
	call := gitCall{Args: args}
	for _, fixture := range fixtures {
		if fixture.Dir != "" && fixture.Dir != call.dashCDir() {
			continue
		}
		if !hasPrefix(call.subject(), fixture.Match) {
			continue
		}
		if fixture.IfPresent != "" {
			if _, err := os.Lstat(fixture.IfPresent); err != nil {
				continue
			}
		}
		if fixture.Input != "" && fixture.Input != input {
			continue
		}
		if fixture.processOnly() != "" {
			if err := fixture.actAsProcess(); err != nil {
				return fakeFault(err)
			}
		}
		if err := fixture.actOnDisk(); err != nil {
			return fakeFault(err)
		}
		if fixture.StoreCommits {
			ids, err := storedIDs(input)
			if err != nil {
				return fakeFault(err)
			}
			return gitAnswer{stdout: ids}
		}
		return gitAnswer{stdout: fixture.Stdout, stderr: fixture.Stderr, exit: fixture.Exit}
	}
	return gitAnswer{stderr: fmt.Sprintf("fake git: no fixture matches %v\n", call.subject()), exit: 127}
}

// storedIDs answers the SHA-1 id, one a line, of the commit each file named in
// PATHS holds.
func storedIDs(paths string) (string, error) {
	var ids strings.Builder
	for path := range strings.Lines(paths) {
		body, err := os.ReadFile(strings.TrimSuffix(path, "\n"))
		if err != nil {
			return "", fmt.Errorf("reading an object to store: %w", err)
		}
		ids.WriteString(storedID(string(body)) + "\n")
	}
	return ids.String(), nil
}

// storedID is the SHA-1 id git gives a commit whose stored bytes are BODY.
func storedID(body string) string {
	return fmt.Sprintf("%x", sha1.Sum(fmt.Appendf(nil, "commit %d\x00%s", len(body), body)))
}

// actOnDisk carries out what the fixture does to the filesystem before it
// answers.
func (f gitFixture) actOnDisk() error {
	if f.Absent != "" {
		if _, err := os.Lstat(f.Absent); err == nil {
			return fmt.Errorf("%s exists, and the fixture requires it absent", f.Absent)
		}
	}
	if f.MoveFrom != "" {
		if err := os.Rename(f.MoveFrom, f.MoveTo); err != nil {
			return fmt.Errorf("moving %s: %w", f.MoveFrom, err)
		}
	}
	for _, path := range append([]string{f.RemovePath}, f.RemovePaths...) {
		if path == "" {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("removing %s: %w", path, err)
		}
	}
	for _, path := range []string{f.MakeDir, f.MakeAlso} {
		if path == "" {
			continue
		}
		if err := os.MkdirAll(path, 0o755); err != nil {
			return fmt.Errorf("making %s: %w", path, err)
		}
	}
	return nil
}

// actAsProcess carries out what the fixture does to the process answering it
// (processOnly). It runs in a re-executed fake alone: checkInProcess keeps
// every such fixture out of the test's own process, which it would kill or
// hang.
func (f gitFixture) actAsProcess() error {
	if f.HolderFifo != "" {
		// cat (by path: the fake runs with an empty PATH) opens the pipe for reading, which waits for the test's
		// writer, then reads to the writer's close: it lives exactly until
		// the test releases it, with this git's stdout and stderr.
		holder := exec.Command("/bin/sh", "-c", `exec /bin/cat <"$0" >/dev/null`, f.HolderFifo)
		holder.Stdout, holder.Stderr = os.Stdout, os.Stderr
		if err := holder.Start(); err != nil {
			return fmt.Errorf("starting the output holder: %w", err)
		}
	}
	if f.BlockOnFifo != "" {
		pipe, err := os.OpenFile(f.BlockOnFifo, os.O_RDONLY, 0)
		if err != nil {
			return fmt.Errorf("opening %s: %w", f.BlockOnFifo, err)
		}
		// The write end is never written to, so this read blocks until the
		// process is killed. That is the whole point.
		var one [1]byte
		if _, err := pipe.Read(one[:]); err != nil {
			return fmt.Errorf("reading %s: %w", f.BlockOnFifo, err)
		}
	}
	if f.KillSelfWith != 0 {
		if err := syscall.Kill(os.Getpid(), syscall.Signal(f.KillSelfWith)); err != nil {
			return fmt.Errorf("killing itself with %d: %w", f.KillSelfWith, err)
		}
		// A SIGKILL SENT TO ITSELF IS NOT DEATH BEFORE kill(2) RETURNS.
		// The kernel tears the process down on some thread's way back to
		// user space, and this thread raced on to the "survived" exit
		// below and exited 120 under load (TestAGitKilledByASignalIsRecordedWithTheSignal
		// read a record with no signal, 2026-10-06). SIGKILL cannot be
		// survived, so it is waited for: a read on a pipe this process
		// holds both ends of blocks until the process is gone (blocked I/O
		// is not a deadlock to the Go runtime, as an empty select is).
		if syscall.Signal(f.KillSelfWith) == syscall.SIGKILL {
			r, w, err := os.Pipe()
			if err != nil {
				return fmt.Errorf("a pipe to await its own SIGKILL: %w", err)
			}
			var one [1]byte
			_, err = r.Read(one[:])
			runtime.KeepAlive(w)
			return fmt.Errorf("awaiting its own SIGKILL: %w", err)
		}
		// A catchable signal can be survived, and saying so is better
		// than pretending the fixture answered.
		return fmt.Errorf("survived signal %d", f.KillSelfWith)
	}
	return nil
}

// fakeGitMain is the fake git as a process of its own, running in the
// re-executed test binary.
func fakeGitMain() {
	stateDir, args := os.Getenv(fakeGitStateDir), os.Args[1:]

	var answer gitAnswer
	if input, err := io.ReadAll(os.Stdin); err != nil {
		answer = fakeFault(fmt.Errorf("reading standard input: %w", err))
	} else if fixtures, err := receiveCall(stateDir, args, string(input)); err != nil {
		answer = fakeFault(err)
	} else {
		answer = answerGit(fixtures, args, string(input))
	}
	io.WriteString(os.Stdout, answer.stdout)
	io.WriteString(os.Stderr, answer.stderr)
	os.Exit(answer.exit)
}

// receiveCall appends this process's invocation, which read INPUT on its
// standard input, to the call log in STATEDIR and answers the fixtures scripted there.
func receiveCall(stateDir string, args []string, input string) ([]gitFixture, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("reading the working directory: %w", err)
	}
	record, err := json.Marshal(gitCall{Cwd: cwd, Args: args, Env: os.Environ(), Input: input, Pid: os.Getpid()})
	if err != nil {
		return nil, fmt.Errorf("encoding the call: %w", err)
	}
	log, err := os.OpenFile(filepath.Join(stateDir, "calls.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening the call log: %w", err)
	}
	if _, err := log.Write(append(record, '\n')); err != nil {
		return nil, errors.Join(fmt.Errorf("recording the call: %w", err), log.Close())
	}
	if err := log.Close(); err != nil {
		return nil, fmt.Errorf("closing the call log: %w", err)
	}

	raw, err := os.ReadFile(filepath.Join(stateDir, "fixtures.json"))
	if err != nil {
		return nil, fmt.Errorf("reading the fixtures: %w", err)
	}
	var fixtures []gitFixture
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		return nil, fmt.Errorf("decoding the fixtures: %w", err)
	}
	return fixtures, nil
}

// --- the client under test ---------------------------------------------

// testSurfaces is the dlog.Surfaces double. gitclient logs everything
// globally — it is a leaf handed arbitrary repository and worktree directories
// with no workspace identity — so every other method here panics rather than
// pretending to be reachable.
type testSurfaces struct {
	global *dlog.TestLogger
	// dirEvents records every DetachDir and AttachDir call, in order, as
	// "detach <dir>" and "attach <dir>".
	dirEvents []string
	// dirFailure, when set, is what DetachDir and AttachDir answer.
	dirFailure error
	// attachFailure, when set, is what AttachDir answers in dirFailure's
	// place, so a detach can succeed and the re-attach after it fail.
	attachFailure error
	// processes are the git processes counted, in order: the double is the
	// client's Meter too.
	processes []countedProcess
}

// countedProcess is one ObserveGitProcess.
type countedProcess struct {
	operation string
	outcome   ProcessOutcome
	ran       time.Duration
}

func (s *testSurfaces) ObserveGitProcess(operation string, outcome ProcessOutcome, ran time.Duration) {
	s.processes = append(s.processes, countedProcess{operation, outcome, ran})
}

func newTestSurfaces() *testSurfaces { return &testSurfaces{global: dlog.NewTestLogger()} }

func (s *testSurfaces) Global() dlog.Logger { return s.global }

func (s *testSurfaces) Workspace(string) (dlog.Logger, error) {
	panic("gitclient must never resolve a workspace sink: it is a leaf with no workspace identity")
}

func (s *testSurfaces) WorkspaceOrCentral(string) dlog.Logger {
	panic("gitclient must never resolve a workspace sink: it is a leaf with no workspace identity")
}

func (s *testSurfaces) ShimSink(string) (dlog.Borrowed, error) {
	panic("gitclient must never borrow a shim sink")
}

// BindWorkspaceIDs implements dlog.Surfaces. This double answers its own
// workspace ids, so there is no lookup to install.
func (s *testSurfaces) BindWorkspaceIDs(dlog.WorkspaceIDLookup) {}

func (s *testSurfaces) ShimRollRequests() <-chan dlog.ShimRollRequest { return nil }

func (s *testSurfaces) BindRecordCounter(dlog.RecordCounter)      {}
func (s *testSurfaces) RetainDirectory(string, func(string) bool) {}
func (s *testSurfaces) BindBeforePrune(func(string))              {}
func (s *testSurfaces) DiscardWorkspace(string, string, bool) (dlog.DiscardReport, error) {
	return dlog.DiscardReport{}, nil
}

func (s *testSurfaces) DetachDir(dir string) error {
	s.dirEvents = append(s.dirEvents, "detach "+dir)
	return s.dirFailure
}

func (s *testSurfaces) AttachDir(dir string) error {
	s.dirEvents = append(s.dirEvents, "attach "+dir)
	if s.attachFailure != nil {
		return s.attachFailure
	}
	return s.dirFailure
}

func (s *testSurfaces) ClientLog(string, dlog.ClientRecord) error {
	panic("gitclient must never persist a client record")
}

func (s *testSurfaces) CentralClientLog(dlog.ClientRecord) error {
	panic("gitclient must never persist a client record")
}

func (s *testSurfaces) Evict(string) error {
	panic("gitclient must never evict a workspace's sinks")
}

func (s *testSurfaces) Close() error { return nil }

func (s *testSurfaces) records() []dlog.Record { return s.global.Records() }

// newTestClient builds the client under test. Its children go to the in-process
// fake while one is installed (newFakeGit), and otherwise to the runChild New
// itself set, so the tests on a real child prove what New builds.
func newTestClient(t *testing.T) (testGit, *testSurfaces) {
	t.Helper()
	t.Setenv("ZETTEL_FORBID_VENDOR_CALLS", "1")

	surfaces := newTestSurfaces()
	git, err := New(surfaces, surfaces)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c := git.(*client)
	built := c.runChild
	c.runChild = func(ctx context.Context, spec childSpec) childEnd {
		if installed != nil {
			return installed.runChild(ctx, spec)
		}
		return built(ctx, spec)
	}
	return git.(testGit), surfaces
}

// testGit is the whole leaf: what the daemon's services ask of git, and what
// the workspaces' worktrees are made with.
type testGit interface {
	Git
	WorkspaceWorktrees
}

// recordFor finds the first captured record with that level and operation.
func recordFor(records []dlog.Record, level, operation string) (dlog.Record, bool) {
	return dlog.FindRecord(records, dlog.RecordQuery{Level: level, Operation: operation})
}

// existingDir makes a real directory, for the two methods whose answer depends
// on the filesystem rather than on git.
func existingDir(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("making %s: %v", dir, err)
	}
	return dir
}

// existingWorktreeDir makes a real directory shaped as a worktree git
// registers: it holds the `.git` file a linked worktree carries. The removal
// methods read that file to tell a registered worktree, which git moves and
// removes, from an orphan directory, which they move and remove themselves.
func existingWorktreeDir(t *testing.T, name string) string {
	t.Helper()
	dir := existingDir(t, name)
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /repo/.git/worktrees/"+name+"\n"), 0o644); err != nil {
		t.Fatalf("writing %s/.git: %v", dir, err)
	}
	return dir
}

// --- the in-process fake stands in for a real child ----------------------

func TestTheInProcessFakeRefusesWhatOnlyAProcessCanDo(t *testing.T) {
	tests := []struct {
		name    string
		fixture gitFixture
		// wantField is the field the refusal names; empty is no refusal.
		wantField string
	}{
		{name: "a git that blocks", fixture: blocks("/a/fifo", "fetch"), wantField: "BlockOnFifo"},
		{name: "a git that is killed", fixture: killedBy(syscall.SIGKILL, "fetch"), wantField: "KillSelfWith"},
		{name: "a git that leaves a descendant", fixture: leavesHolder("/a/fifo", "", "fetch"), wantField: "HolderFifo"},
		{name: "a git that answers", fixture: ok("", "fetch")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act: the refused fixture stands behind one that is not.
			err := checkInProcess([]gitFixture{ok("", "status"), tt.fixture})

			// Assert.
			if tt.wantField == "" {
				if err != nil {
					t.Fatalf("checkInProcess = %v, want no refusal", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "sets "+tt.wantField) {
				t.Fatalf("checkInProcess = %v, want a refusal naming %s", err, tt.wantField)
			}
		})
	}
}

func TestTheInProcessFakeStartsNothingExecWouldNotStart(t *testing.T) {
	done, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name string
		ctx  context.Context
		dir  string
		args []string
		env  []string
	}{
		{name: "a context already done", ctx: done, dir: "/", args: []string{"status"}},
		{name: "no directory to run in", ctx: context.Background(), args: []string{"status"}},
		{name: "an argument holding a NUL", ctx: context.Background(), dir: "/", args: []string{"a\x00b"}},
		{name: "a binding holding a NUL", ctx: context.Background(), dir: "/", args: []string{"status"}, env: []string{"A=b\x00c"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			fake := newFakeGit(t, ok("answered\n"))

			// Act.
			end := fake.runChild(tt.ctx, childSpec{exe: inProcessGit, dir: tt.dir, args: tt.args, env: tt.env})

			// Assert.
			if end.err == nil || end.pid != 0 || len(fake.calls()) != 0 {
				t.Fatalf("runChild = %+v with calls %v, want a child that never started", end, subjects(fake.calls()))
			}
		})
	}
}

// TestBothFakesReceiveTheSameCall holds the in-process fake to the real child:
// what a test reads off its record is what the process would have received.
func TestBothFakesReceiveTheSameCall(t *testing.T) {
	// Arrange: a variable bound twice, which exec hands on as its last binding.
	t.Setenv("GIT_EDITOR", "inherited")
	t.Setenv("GIT_DIR", "/elsewhere/.git")
	extra := []string{"GIT_EDITOR=true", MergeQueueMarker + "=1"}
	received := func(harness func(*testing.T, ...gitFixture) *fakeGit) (gitCall, invocation) {
		git, _ := newTestClient(t)
		fake := harness(t, gitFixture{Match: []string{"merge"}, Stdout: "out\n", Stderr: "err\n", Exit: 3})
		in, err := git.(*client).invokeVia(context.Background(), "test.operation", gitBinary, "/repo", extra, "read me\n", "merge", "", "a b")
		if err != nil {
			t.Fatalf("invoke: %v", err)
		}
		call := fake.only()
		if in.pid != call.Pid {
			t.Fatalf("invoke answered pid %d, the fake recorded %d", in.pid, call.Pid)
		}
		// Each run has its own pid and duration, and the environment holds
		// what the shell and the harness of the real child add to it.
		in.pid, in.duration, call.Pid = 0, 0, 0
		var env []string
		for _, name := range []string{"GIT_EDITOR", "GIT_DIR", MergeQueueMarker, "GIT_TERMINAL_PROMPT", "LC_ALL", "HOME"} {
			env = append(env, envValues(call.Env, name)...)
		}
		call.Env = env
		return call, in
	}

	// Act.
	inProcessCall, inProcessAnswer := received(newFakeGit)
	realCall, realAnswer := received(newFakeGitProcess)

	// Assert.
	if !reflect.DeepEqual(inProcessCall, realCall) {
		t.Fatalf("the in-process fake received %+v, a real child %+v", inProcessCall, realCall)
	}
	if !reflect.DeepEqual(inProcessAnswer, realAnswer) {
		t.Fatalf("the in-process fake answered %+v, a real child %+v", inProcessAnswer, realAnswer)
	}
}
