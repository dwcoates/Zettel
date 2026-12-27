// Package integration holds the shim-claude-sidecar's BLACK-BOX suite: the real
// sidecar binary runs as a subprocess against an in-process fake store that
// keeps what the store's contract makes durable, records what the sidecar
// wrote, and answers scripted results. The real shim-store is never started
// here (AGENTS.md, "A system's integration tests run that system alone").
//
// NOTHING HERE REACHES INSIDE THE SIDECAR. Every assertion is made on what
// crossed the wire (store.v1 envelopes around conversation.v1 facts, read back
// from the store's own read verbs) or on the sidecar's structured log. The
// vendor's files are BUILT here — copied from tests/testdata/corpus and the captured
// transcript under testdata/projects/ into vendor-shaped trees —
// and GROWN line by line with an fsync after each append, so the sidecar sees
// exactly what a writing vendor produces.
//
// SYNCHRONIZATION IS ALWAYS A REAL SIGNAL: a WatchAgentSession frame, a channel
// the fake store feeds on every WriteBatch, or a bounded ticker-driven re-read
// of a store verb. There is no time.Sleep anywhere in this package.
package integration

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
	"google.golang.org/protobuf/proto"

	sharedlogging "zettel/logging"
	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
	"zettel/proto/store/v1/storev1connect"
	"zettel/protohelpers/keepalivelines/keepalivelinestest"
	"zettel/protohelpers/storewrite"
	"zettel/shim-claude-sidecar/internal/recorded"
	"zettel/shim-claude-sidecar/internal/storeclient/settlementtest"
	"zettel/shim-claude-sidecar/internal/testclose"
	"zettel/testrun/testenv"
)

// ---------------------------------------------------------------------------
// Contract constants — the vocabulary the briefs pin.
// ---------------------------------------------------------------------------

const (
	// spoolUID is the uid segment of the vendor's spool root (claude-<uid>).
	spoolUID = "501"

	// waitBudget bounds every "wait until the store shows X" helper. Exceeding
	// it is a test failure, never a retry.
	//
	// 10s is ~3x the observed healthy max of the slowest WHOLE subject in this
	// package (2.82s, TestMockKeepAliveTurnsNeverReachAPage, measured on a
	// green `go test ./integration/ -count=1 -json` run at the package's own
	// parallelism on a contended machine; 0.92s measured alone). A whole
	// subject's wall time is an upper bound on any single wait inside it, so
	// the budget has that margin over every individual wait several times over.
	//
	// It was 50s, on a stated basis of a ~16.6s healthy max for
	// TestMockScenariosShardN/!subagent. That scenario measures 0.33s and no subtest
	// in the package exceeds 0.87s, so the number was ~50x its own premise and
	// a single red burned 50s of the suite's wall time proving nothing.
	waitBudget = 10 * time.Second
)

// ---------------------------------------------------------------------------
// Repository layout, resolved from this file's own location.
//
// The paths are derived rather than written relative to the test's cwd, so
// the suite is correct wherever the worktree lives.
// ---------------------------------------------------------------------------

type layout struct {
	integrationDir string // .../agent-shim/claude/shim-sidecar/integration
	sidecarDir     string // .../agent-shim/claude/shim-sidecar
	agentShimDir   string // .../agent-shim
	moduleRoot     string // ...
	corpusDir      string // .../tests/testdata/corpus
	projectsDir    string // .../testdata/projects
}

func resolveLayout() (layout, error) {
	// A test runs in its package's directory (runtime.Caller's file carries
	// no absolute path under -trimpath).
	here, err := os.Getwd()
	if err != nil {
		return layout{}, fmt.Errorf("the working directory, which is the integration package's: %w", err)
	}
	l := layout{integrationDir: here}
	l.sidecarDir = filepath.Dir(l.integrationDir)
	l.agentShimDir = filepath.Dir(filepath.Dir(l.sidecarDir)) // shim-sidecar -> claude -> agent-shim
	l.moduleRoot = filepath.Dir(l.agentShimDir)
	l.corpusDir = filepath.Join(l.moduleRoot, "tests", "testdata", "corpus")
	l.projectsDir = filepath.Join(l.sidecarDir, "testdata", "projects")
	for name, dir := range map[string]string{
		"sidecar module":         l.sidecarDir,
		"golden corpus":          l.corpusDir,
		"captured projects tree": l.projectsDir,
	} {
		if _, err := os.Stat(dir); err != nil {
			return layout{}, fmt.Errorf("%s not found at %s: %w", name, dir, err)
		}
	}
	return l, nil
}

// ---------------------------------------------------------------------------
// TestMain: build the sidecar once, and the shim's lock helper the mocked
// vendor spawns.
// ---------------------------------------------------------------------------

var (
	repo       layout
	sidecarBin string
	// itestBinDir is where this process builds the programs a test run did
	// not hand it, made on the first such build (itestBinDirOnce) and removed
	// as the suite ends.
	itestBinDir string
)

func TestMain(m *testing.M) {
	os.Exit(runSuite(m))
}

// itestBinDirOnce answers itestBinDir, making it on first use.
func itestBinDirOnce() (string, error) {
	if itestBinDir != "" {
		return itestBinDir, nil
	}
	dir, err := os.MkdirTemp("", "zettel-itest-bin-")
	if err != nil {
		return "", fmt.Errorf("temp bin dir: %w", err)
	}
	itestBinDir = dir
	return dir, nil
}

func runSuite(m *testing.M) int {
	l, err := resolveLayout()
	if err != nil {
		fmt.Fprintf(os.Stderr, "integration: %v\n", err)
		return 1
	}
	repo = l

	// NO SIDECAR THIS SUITE STARTS REPORTS INTO THE OWNER'S RUN DIRECTORY. Every
	// launcher passes its own ZETTEL_LOCK_DIR, and this is the floor under
	// one that forgets: the ambient environment every launcher inherits names
	// a throwaway directory, never $ZETTEL_HOME/run, where a test's
	// build report made the next daemon boot restart the live sidecar.
	if os.Getenv("ZETTEL_LOCK_DIR") == "" {
		runDir, err := os.MkdirTemp("", "zettel-itest-run-")
		if err != nil {
			fmt.Fprintf(os.Stderr, "integration: temp run dir: %v\n", err)
			return 1
		}
		defer func() {
			if err := os.RemoveAll(runDir); err != nil {
				fmt.Fprintf(os.Stderr, "integration: removing temp run dir %s: %v\n", runDir, err)
			}
		}()
		if err := os.Setenv("ZETTEL_LOCK_DIR", runDir); err != nil {
			fmt.Fprintf(os.Stderr, "integration: isolate the run dir: %v\n", err)
			return 1
		}
	}

	// A TEST RUN BUILDS THE PROGRAMS ONCE (testenv.Programs): the sidecar and
	// the shim's lock helper come from its programs directory. Outside a run,
	// this process builds the sidecar now and the lock helper on first use.
	defer func() {
		if itestBinDir == "" {
			return
		}
		if err := os.RemoveAll(itestBinDir); err != nil {
			fmt.Fprintf(os.Stderr, "integration: removing temp bin dir %s: %v\n", itestBinDir, err)
		}
	}()
	sidecar, err := testenv.ProgramOr(os.Getenv, "shim-claude-sidecar", func() (string, error) {
		dir, err := itestBinDirOnce()
		if err != nil {
			return "", err
		}
		out := filepath.Join(dir, "shim-claude-sidecar")
		if err := goBuild(repo.sidecarDir, out); err != nil {
			return "", fmt.Errorf("building the sidecar: %w", err)
		}
		return out, nil
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "integration: %v\n", err)
		return 1
	}
	sidecarBin = sidecar

	// Nothing here ever reaches a vendor; the guard is stated so a regression
	// that tried would fail loudly rather than silently make a call.
	if err := os.Setenv("ZETTEL_FORBID_VENDOR_CALLS", "1"); err != nil {
		fmt.Fprintf(os.Stderr, "integration: %v\n", err)
		return 1
	}
	return m.Run()
}

func goBuild(moduleDir, out string) error {
	// -buildvcs=false: a test build never asks git to stamp the binary (no
	// test runs real git, owner rule).
	cmd := exec.Command("go", "build", "-buildvcs=false", "-o", out, ".")
	cmd.Dir = moduleDir
	cmd.Env = append(os.Environ(), "GOFLAGS=")
	combined, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("go build in %s failed: %v\n%s", moduleDir, err, combined)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Short UDS paths. macOS caps a sockaddr_un at ~104 bytes, and t.TempDir() is
// already longer than that, so every socket lives directly under os.TempDir().
// ---------------------------------------------------------------------------

func shortSocketPath(t *testing.T, tag string) string {
	t.Helper()
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("random socket suffix: %v", err)
	}
	p := filepath.Join(os.TempDir(), fmt.Sprintf("ar-%s-%s.sock", tag, hex.EncodeToString(buf)))
	t.Cleanup(func() { testclose.RemoveOrFail(t, p) })
	return p
}

// ---------------------------------------------------------------------------
// The vendor-shaped file tree.
//
// The vendor writes:
//   <config-root>/projects/<cwd-slug>/<session>.jsonl
//   <config-root>/projects/<cwd-slug>/<session>/subagents/agent-<id>.jsonl
//   <config-root>/projects/<cwd-slug>/<session>/subagents/agent-<id>.meta.json
//   <spool-root>/claude-<uid>/<cwd-slug>/<session>/tasks/<task-id>.output
// ---------------------------------------------------------------------------

type vendorTree struct {
	t         *testing.T
	Root      string // a --config-roots entry
	SpoolRoot string // a --spool-root value
	// live is the subject's state root, where a session is made LIVE the way a
	// shim makes one (helpers_live_test.go). Every tree of one subject shares it.
	live *liveRoot
}

func newVendorTree(t *testing.T) *vendorTree {
	t.Helper()
	base := t.TempDir()
	v := &vendorTree{
		t:         t,
		Root:      filepath.Join(base, "config-root"),
		SpoolRoot: filepath.Join(base, "spool-root"),
		live:      liveRootFor(t),
	}
	mustMkdirAll(t, filepath.Join(v.Root, "projects"))
	mustMkdirAll(t, filepath.Join(v.SpoolRoot, "claude-"+spoolUID))
	return v
}

func (v *vendorTree) projectDir(slug string) string {
	return filepath.Join(v.Root, "projects", slug)
}

// sessionPath is the transcript path of a LIVE Zettel session: asking for
// it makes the session live (helpers_live_test.go), because only an active
// workspace's files are read.
func (v *vendorTree) sessionPath(slug, session string) string {
	v.live.activate(v.t, session)
	return v.inactiveSessionPath(slug, session)
}

// inactiveSessionPath is the transcript path of a session that is NOT live: a
// session run outside Zettel, a closed workspace's, or a rotation whose
// link has not landed yet.
func (v *vendorTree) inactiveSessionPath(slug, session string) string {
	return filepath.Join(v.projectDir(slug), session+".jsonl")
}

func mustMkdirAll(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
}

// ---------------------------------------------------------------------------
// A file the "vendor" is still writing: every append is followed by an fsync,
// so the sidecar reads a partially-written file exactly as it would in life.
// ---------------------------------------------------------------------------

type growingFile struct {
	t    *testing.T
	path string
	f    *os.File
	n    int64
}

func newGrowingFile(t *testing.T, path string) *growingFile {
	t.Helper()
	mustMkdirAll(t, filepath.Dir(path))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	g := &growingFile{t: t, path: path, f: f, n: info.Size()}
	// ErrClosed is not a teardown fault: Remove (below) already closed f as
	// part of deleting the file out from under the reader, and this Cleanup
	// still runs after it.
	t.Cleanup(func() {
		if err := f.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("closing %s: %v", path, err)
		}
	})
	return g
}

// AppendLine writes one JSONL record (newline-terminated) and fsyncs. It
// returns the offset the record STARTED at, which is what a write_id digest and
// a cursor are both stated in.
func (g *growingFile) AppendLine(line string) int64 {
	g.t.Helper()
	if strings.HasSuffix(line, "\n") {
		return g.AppendRaw([]byte(line))
	}
	return g.AppendRaw([]byte(line + "\n"))
}

// AppendRaw writes arbitrary bytes — used for spools, and for cutting a line in
// half so the carry path is exercised.
func (g *growingFile) AppendRaw(b []byte) int64 {
	g.t.Helper()
	start := g.n
	if _, err := g.f.Write(b); err != nil {
		g.t.Fatalf("append to %s: %v", g.path, err)
	}
	if err := g.f.Sync(); err != nil {
		g.t.Fatalf("fsync %s: %v", g.path, err)
	}
	g.n += int64(len(b))
	return start
}

func (g *growingFile) Offset() int64 { return g.n }
func (g *growingFile) Path() string  { return g.path }

// ---------------------------------------------------------------------------
// Fixtures: the golden corpus and the captured session transcript.
// ---------------------------------------------------------------------------

// recordingHome is the home a recording is replayed under: this machine's.
func recordingHome(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("resolve the home directory to replay recordings under: %v", err)
	}
	return home
}

// recordedLines is readLines over a committed recording, with its home token
// expanded (internal/recorded), so every recorded path is absolute again.
func recordedLines(t *testing.T, path string) []string {
	t.Helper()
	home := recordingHome(t)
	lines := readLines(t, path)
	for i, line := range lines {
		lines[i] = recorded.Expand(line, home)
	}
	return lines
}

// capturedSession names the one real transcript checked into the repository:
// its project slug, its session uuid, and its lines.
type capturedSession struct {
	Slug    string
	Session string
	Lines   []string
}

func loadCapturedSession(t *testing.T) capturedSession {
	t.Helper()
	entries, err := os.ReadDir(repo.projectsDir)
	if err != nil {
		t.Fatalf("read %s: %v", repo.projectsDir, err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(repo.projectsDir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", filepath.Join(repo.projectsDir, e.Name()), err)
		}
		for _, f := range files {
			if !strings.HasSuffix(f.Name(), ".jsonl") {
				continue
			}
			return capturedSession{
				Slug:    recorded.Expand(e.Name(), recordingHome(t)),
				Session: strings.TrimSuffix(f.Name(), ".jsonl"),
				Lines:   recordedLines(t, filepath.Join(repo.projectsDir, e.Name(), f.Name())),
			}
		}
	}
	t.Fatalf("no captured transcript under %s", repo.projectsDir)
	return capturedSession{}
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer testclose.OrFail(t, f)
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<24)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		out = append(out, sc.Text())
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan %s: %v", path, err)
	}
	return out
}

func decodeRecord(t *testing.T, line string) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		t.Fatalf("decode vendor record: %v\n%s", err, line)
	}
	return obj
}

func encodeRecord(t *testing.T, obj map[string]any) string {
	t.Helper()
	b, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("encode vendor record: %v", err)
	}
	return string(b)
}

// withFields returns the record with the named top-level fields replaced. It is
// how a fixture is re-pointed at this test's session, agent, or spool without
// inventing a record shape.
func withFields(t *testing.T, obj map[string]any, kv map[string]any) map[string]any {
	t.Helper()
	out := make(map[string]any, len(obj)+len(kv))
	for k, v := range obj {
		out[k] = v
	}
	for k, v := range kv {
		out[k] = v
	}
	return out
}

// retargetSession re-points a fixture line at this test's session and cwd, so a
// corpus line taken from another capture belongs to the file it is written into.
func retargetSession(t *testing.T, obj map[string]any, session, cwd string) map[string]any {
	t.Helper()
	return withFields(t, obj, map[string]any{"sessionId": session, "cwd": cwd})
}

// ---------------------------------------------------------------------------
// The sidecar under test.
// ---------------------------------------------------------------------------

type sidecarOptions struct {
	StoreSocket string
	// StateDir is the Zettel state root the shim writes its identity
	// records under, passed as --state-dir. A zero value is not passed at all,
	// so the sidecar resolves its production default and no subject that is not
	// about identity is affected.
	StateDir    string
	ConfigRoots []string
	SpoolRoot   string
	LogPath     string
	RescanEvery time.Duration
	ExtraEnv    []string

	// The unclaimed-spool hold. Zero is not passed, so the sidecar keeps its
	// production default.
	UnownedSpoolWindow time.Duration

	// The store-recovery ladder's floor and ceiling. Zero is not passed, so the
	// production ladder (250ms doubling to 10s) stands for every subject that
	// is not about an outage.
	RecoverBackoffMin time.Duration
	RecoverBackoffMax time.Duration
}

func defaultSidecarOptions(t *testing.T, storeSocket string, tree *vendorTree) sidecarOptions {
	t.Helper()
	return sidecarOptions{
		StateDir:    tree.live.state,
		StoreSocket: storeSocket,
		ConfigRoots: []string{tree.Root},
		SpoolRoot:   tree.SpoolRoot,
		LogPath:     filepath.Join(t.TempDir(), "sidecar.log"),
		RescanEvery: 200 * time.Millisecond,
		// The unclaimed-spool hold defaults to 60s in production, which is the
		// whole budget of this suite: a subject that is not ABOUT the hold would
		// simply time out inside it. Subjects that ARE about the hold set their
		// own window.
		UnownedSpoolWindow: 200 * time.Millisecond,
		// THE RECOVERY LADDER IS REAL WALL TIME IN THIS PACKAGE. These subjects
		// run a REAL sidecar process, so the injected clock the unit tests
		// advance (sidecar.now / sidecar.jitter) does not reach it: an outage
		// subject waits out production's own rungs, 250ms doubling to 10s. The
		// suite runs the ladder at 5ms/20ms — the SAME ladder, with the same
		// doubling and the same ceiling-held-forever behavior, at a scale the
		// suite can observe rather than sit through. The shape is what these
		// subjects assert; the durations are production's business.
		RecoverBackoffMin: 5 * time.Millisecond,
		RecoverBackoffMax: 20 * time.Millisecond,
	}
}

// ---------------------------------------------------------------------------
// A child process's own output, kept with the subject that started it.
// ---------------------------------------------------------------------------

// childOutputCap bounds what one child's captured output may hold, so a process
// that loops on an error cannot grow the harness without bound. Everything past
// it is dropped and the drop is STATED, never silently swallowed.
const childOutputCap = 256 << 10

// childOutput collects one child process's stdout and stderr and hands them to
// the subject that started it — and only to that subject, only when it FAILED.
//
// Every one of these children (the sidecar, the real store, the mocked vendor)
// used to write straight to the test binary's own os.Stderr. Serially that read
// as a transcript; in parallel it is a dozen processes interleaving on one fd,
// which buries the evidence a failing subject actually needs and, worse,
// garbles `go test -json`: stray writes are attributed to whichever test the
// parser thinks is current, and a subject's own PASS line can be lost that way.
//
// The evidence is not discarded — each child also writes its own log file, and
// this buffer is printed through t.Logf on failure, where it belongs.
type childOutput struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	dropped  int
	overflow bool
}

func (c *childOutput) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := childOutputCap - c.buf.Len(); room < len(p) {
		if room > 0 {
			c.buf.Write(p[:room])
		}
		c.dropped += len(p) - max(room, 0)
		c.overflow = true
		return len(p), nil
	}
	return c.buf.Write(p)
}

// String answers what the child wrote, saying how much was dropped past the cap.
func (c *childOutput) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.overflow {
		return fmt.Sprintf("%s\n(%d more bytes dropped past the cap)", c.buf.String(), c.dropped)
	}
	return c.buf.String()
}

// captureChild answers the writer a child's stdout and stderr are pointed at,
// and registers the cleanup that prints it if the subject failed.
func captureChild(t *testing.T, what string) *childOutput {
	t.Helper()
	c := &childOutput{}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.buf.Len() == 0 {
			return
		}
		if c.overflow {
			t.Logf("%s wrote this to its stdout/stderr (%d further byte(s) dropped at the %d-byte cap):\n%s",
				what, c.dropped, childOutputCap, c.buf.String())
			return
		}
		t.Logf("%s wrote this to its stdout/stderr:\n%s", what, c.buf.String())
	})
	return c
}

type sidecarProc struct {
	t       *testing.T
	cmd     *exec.Cmd
	LogPath string
	Daemon  *fakeClientLog
	done    chan error
	// stopped reports the test asked the process to leave (Stop, Kill, a
	// subject's own signal): its exit is then no fault. It is read by the
	// process's waiter goroutine, so it is atomic.
	stopped atomic.Bool
}

func startSidecar(t *testing.T, opts sidecarOptions) *sidecarProc {
	t.Helper()
	if opts.StateDir == "" {
		opts.StateDir = liveRootFor(t).state
	}
	daemon := startFakeClientLog(t, opts.StateDir, opts.LogPath, opts.ConfigRoots)
	mustMkdirAll(t, filepath.Dir(opts.LogPath))
	args := []string{
		"--store-socket", opts.StoreSocket,
		"--config-roots", strings.Join(opts.ConfigRoots, ","),
		"--spool-root", opts.SpoolRoot,
		"--log", opts.LogPath,
		"--rescan-interval", opts.RescanEvery.String(),
	}
	if opts.StateDir != "" {
		args = append(args, "--state-dir", opts.StateDir)
	}
	for _, window := range []struct {
		flag  string
		value time.Duration
	}{
		{"--unowned-spool-window", opts.UnownedSpoolWindow},
		{"--recover-backoff-min", opts.RecoverBackoffMin},
		{"--recover-backoff-max", opts.RecoverBackoffMax},
	} {
		if window.value == 0 {
			continue
		}
		args = append(args, window.flag, window.value.String())
	}
	cmd := exec.Command(sidecarBin, args...)
	cmd.Env = make([]string, 0, len(os.Environ())+len(opts.ExtraEnv)+3)
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "ZETTEL_LOG_LEVEL=") &&
			!strings.HasPrefix(value, "ZETTEL_LOG_LEVEL_UNTIL=") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	cmd.Env = append(cmd.Env,
		"ZETTEL_STORE_SOCKET="+opts.StoreSocket,
		"ZETTEL_FORBID_VENDOR_CALLS=1",
		// A private lock dir keeps the boot's build-report write
		// (zettel/logging/buildreport) out of the owner's real
		// $ZETTEL_HOME/run.
		// It is also where the sidecar probes the shims' WORKSPACE LOCKS, so a
		// session the subject made live (helpers_live_test.go) is one this
		// sidecar reads.
		"ZETTEL_LOCK_DIR="+liveLockDir(opts.StateDir),
	)
	// A PROFILING RUN PROFILES THE SIDECAR'S WHOLE LIFE into the test's own
	// directory (testenv.ExitProfile).
	profileEnv, _ := testenv.ExitProfile(t)
	cmd.Env = append(cmd.Env, profileEnv...)
	hasLogLevel, hasUntil := false, false
	for _, value := range opts.ExtraEnv {
		if strings.HasPrefix(value, "ZETTEL_LOG_LEVEL=") {
			hasLogLevel = true
		}
		if strings.HasPrefix(value, "ZETTEL_LOG_LEVEL_UNTIL=") {
			hasUntil = true
		}
	}
	if !hasLogLevel {
		cmd.Env = append(cmd.Env, "ZETTEL_LOG_LEVEL=info")
	}
	if hasLogLevel && !hasUntil {
		// A level other than info is a window, never a standing setting
		// (proto/vocab/log-level-window.json): the harness grants the level a
		// test asks for the longest window there is.
		cmd.Env = append(cmd.Env, fmt.Sprintf("ZETTEL_LOG_LEVEL_UNTIL=%d", time.Now().Add(5*time.Minute).Unix()))
	}
	cmd.Env = append(cmd.Env, opts.ExtraEnv...)
	captured := captureChild(t, "the sidecar (log: "+opts.LogPath+")")
	cmd.Stdout = captured
	cmd.Stderr = captured
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sidecar: %v", err)
	}
	p := &sidecarProc{t: t, cmd: cmd, LogPath: opts.LogPath, Daemon: daemon, done: make(chan error, 1)}
	go waitLatched(t, "the sidecar", cmd, &p.stopped, captured, p.done)
	t.Cleanup(p.Stop)
	return p
}

// Stop sends SIGTERM and waits for the process to leave — the orderly stop the
// restart-recovery subject uses to cut the sidecar off mid-file.
func (p *sidecarProc) Stop() {
	p.t.Helper()
	if p.stopped.Swap(true) {
		return
	}
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-p.done:
	case <-time.After(waitBudget):
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		<-p.done
		p.t.Fatalf("sidecar did not exit within %s of SIGTERM", waitBudget)
	}
}

// ---------------------------------------------------------------------------
// A Connect client over a UNIX domain socket.
// ---------------------------------------------------------------------------

// udsHTTPClient answers a Connect client's http.Client over one unix socket.
//
// The transport is WRAPPED, and the wrapper is not optional: connect-go
// withdraws a declared-length request body the moment `Do` returns, which a
// peer that answers on the request HEAD turns into a request contradicting its
// own Content-Length and a connection the transport tears down under every
// other call riding it. See {@link ownedRequestBody} for the whole defect and
// the trace that proves it.
func udsHTTPClient(socket string) *http.Client {
	return &http.Client{
		Transport: &ownedRequestBody{next: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
		}},
	}
}

// storeClientOver answers a store client riding hc.
func storeClientOver(hc *http.Client) storev1connect.ShimStoreClient {
	return storev1connect.NewShimStoreClient(hc, "http://store")
}

// ---------------------------------------------------------------------------
// Reading a book back out of the real store.
// ---------------------------------------------------------------------------

// cursorByPath reads the sidecar's persisted cursors and returns the one for a
// path. Looking a cursor up by PATH rather than by a locally computed file_id
// keeps the assertion independent of the store's dev:inode spelling.
func cursorByPath(ctx context.Context, t *testing.T, c storev1connect.ShimStoreClient, path string) *storev1.CursorState {
	t.Helper()
	for _, cs := range allCursors(ctx, t, c) {
		if samePath(cs.GetPath(), path) {
			return cs
		}
	}
	return nil
}

func allCursors(ctx context.Context, t *testing.T, c storev1connect.ShimStoreClient) []*storev1.CursorState {
	t.Helper()
	res, err := c.GetSidecarCursors(ctx, connect.NewRequest(&storev1.GetSidecarCursorsRequest{}))
	if err != nil {
		t.Fatalf("GetSidecarCursors: %v", err)
	}
	if f := res.Msg.GetFailure(); f != nil {
		t.Fatalf("GetSidecarCursors refused: %s", f.GetDetail())
	}
	return res.Msg.GetSuccess().GetCursors()
}

// samePath compares two paths after resolving the macOS /tmp -> /private/tmp
// symlink, which is exactly the comparison the sidecar itself must make.
func samePath(a, b string) bool {
	return resolved(a) == resolved(b)
}

// resolved answers a path's canonical spelling.
//
// IT RESOLVES THE DIRECTORY, NOT THE FILE. filepath.EvalSymlinks fails on a path
// whose last element does not exist, and the subjects that matter most here are
// exactly the ones about a file that was DELETED — so resolving the whole path
// left "/var/…/spool" and "/private/var/…/spool" comparing unequal the moment
// the file vanished, and every vanished-file assertion silently stopped
// matching the reader's own record of it.
func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	dir, base := filepath.Split(p)
	if dir == "" {
		return p
	}
	if r, err := filepath.EvalSymlinks(filepath.Clean(dir)); err == nil {
		return filepath.Join(r, base)
	}
	return p
}

// ---------------------------------------------------------------------------
// The FAKE store: an in-process ShimStoreHandler that records every WriteBatch
// and answers scripted results.
// ---------------------------------------------------------------------------

type fakeStore struct {
	t      *testing.T
	Socket string
	// Client reads the fake over its socket, exactly as a store client would,
	// riding httpClient's connections.
	Client     storev1connect.ShimStoreClient
	httpClient *http.Client

	mu      sync.Mutex
	batches []*storev1.WriteBatchRequest
	// acked holds only the batches the fake answered with the SUCCESS arm — the
	// ones that are actually durable. A refused batch is remembered in `batches`
	// (a test proves the same records are re-sent under the same write_ids) but
	// it committed NOTHING, so a helper that waits for a cursor to become
	// durable must never be satisfied by one.
	acked []*storev1.WriteBatchRequest
	// shellRunClaims is every claim the shim would have written, answered
	// to GetShellRunClaims for the ids asked.
	shellRunClaims []*storev1.ShellRunClaimed
	cursors        []*storev1.CursorState
	// taken is closed, and replaced, each time the fake has taken a batch,
	// whatever it answers: the signal awaitTaken waits on.
	taken chan struct{}

	srv     *http.Server
	ln      net.Listener
	done    chan struct{}
	stopped bool
}

var _ storev1connect.ShimStoreHandler = (*fakeStore)(nil)

func startFakeStore(t *testing.T) *fakeStore {
	t.Helper()
	return startFakeStoreAt(t, shortSocketPath(t, "fake"))
}

// startFakeStoreAt binds the fake to a NAMED socket, so a test can take
// the store down and bring it back on the same one.
func startFakeStoreAt(t *testing.T, socket string) *fakeStore {
	t.Helper()
	f, err := serveFakeStore(socket)
	if err != nil {
		t.Fatalf("%v", err)
	}
	f.t = t
	t.Cleanup(f.Stop)
	return f
}

// serveFakeStore starts a fake on socket with no test to answer to: the core
// startFakeStoreAt wraps, and the whole of the shared vendor store, whose
// lifetime is the test binary's.
func serveFakeStore(socket string) (*fakeStore, error) {
	hc := udsHTTPClient(socket)
	f := &fakeStore{
		Socket:     socket,
		Client:     storeClientOver(hc),
		httpClient: hc,
		taken:      make(chan struct{}),
	}
	if err := f.listen(); err != nil {
		return nil, err
	}
	return f, nil
}

// listen serves the fake on its socket.
func (f *fakeStore) listen() error {
	mux := http.NewServeMux()
	path, handler := storev1connect.NewShimStoreHandler(f)
	mux.Handle(path, handler)
	ln, err := net.Listen("unix", f.Socket)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", f.Socket, err)
	}
	done := make(chan struct{})
	f.mu.Lock()
	f.ln = ln
	f.srv = &http.Server{Handler: h2c.NewHandler(mux, &http2.Server{})}
	f.done = done
	srv := f.srv
	f.mu.Unlock()
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	return nil
}

// shutdown stops serving and removes the socket, answering what went wrong.
func (f *fakeStore) shutdown() error {
	f.mu.Lock()
	if f.stopped {
		f.mu.Unlock()
		return nil
	}
	f.stopped = true
	srv, done := f.srv, f.done
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), waitBudget)
	defer cancel()
	shutdownErr := srv.Shutdown(ctx)
	<-done
	// A BOUNCE ENDS EVERY CONNECTION TO THE FAKE, ITS OWN CLIENT'S INCLUDED.
	// The server has closed them, but the client's pool notices a close only
	// when its read loop runs, so a read right after Resume could ride a
	// connection from before the bounce and fail with an unexpected EOF
	// (a store bounce subject, 2026-10-14).
	// Every request has finished by now, so every pooled connection is idle,
	// and dropping them leaves the next read nothing to ride but a new one.
	f.httpClient.CloseIdleConnections()
	if shutdownErr != nil {
		shutdownErr = fmt.Errorf("shut the fake store on %s down: %w", f.Socket, shutdownErr)
	}
	if err := os.Remove(f.Socket); err != nil && !os.IsNotExist(err) {
		return errors.Join(shutdownErr, fmt.Errorf("remove the fake store's socket %s: %w", f.Socket, err))
	}
	return shutdownErr
}

func (f *fakeStore) Stop() {
	f.t.Helper()
	if err := f.shutdown(); err != nil {
		f.t.Error(err)
	}
}

// Resume serves again on the same socket after a Stop, with everything the
// fake made durable before it went down: a store bounce, as the sidecar sees
// one. What a bounce does to the store's own database is the store's suite's.
func (f *fakeStore) Resume() {
	f.t.Helper()
	f.mu.Lock()
	if !f.stopped {
		f.mu.Unlock()
		f.t.Fatal("fakeStore.Resume: the fake is still serving")
	}
	f.stopped = false
	f.mu.Unlock()
	if err := f.listen(); err != nil {
		f.t.Fatalf("serve again: %v", err)
	}
}

// recordCursorAdvance makes a batch's cursor durable WITH the batch, as the
// store commits them (store.v1 EntryBatch.cursor_advance): the file's one
// cursor is replaced, keyed by its file id, and its keep-alive lines are kept
// only while they are complete. Called under f.mu.
func (f *fakeStore) recordCursorAdvance(req *storev1.WriteBatchRequest) {
	advance := req.GetBatch().GetCursorAdvance()
	if advance == nil {
		return
	}
	for i, cs := range f.cursors {
		if cs.GetFileId() == advance.GetFileId() {
			f.cursors[i] = keepalivelinestest.Kept(cs, advance)
			return
		}
	}
	f.cursors = append(f.cursors, keepalivelinestest.Kept(nil, advance))
}

// Book answers the page lines the sidecar wrote into agent's book, as the
// store keeps them: one line per upsert key, the latest write winning at the
// place of its first, and none for a key a later batch retired. A line whose
// owner the sidecar did not know names no book; resolving it is the store's
// own logic, tested in shim-store's suite.
func (f *fakeStore) Book(agent string) []*storev1.StorePageLine {
	f.mu.Lock()
	defer f.mu.Unlock()
	var order []string
	byKey := map[string]*storev1.StorePageLine{}
	for _, b := range f.acked {
		for _, e := range b.GetBatch().GetEntries() {
			line := e.GetAgentUpdate().GetServeableFrame()
			if line == nil || line.GetPageAgentId().GetValue() != agent {
				continue
			}
			if _, seen := byKey[e.GetUpsertKey()]; !seen {
				order = append(order, e.GetUpsertKey())
			}
			byKey[e.GetUpsertKey()] = line
		}
		for _, r := range b.GetBatch().GetRetirements() {
			delete(byKey, r.GetUpsertKey())
		}
	}
	var out []*storev1.StorePageLine
	for _, key := range order {
		if line, ok := byKey[key]; ok {
			out = append(out, line)
		}
	}
	return out
}

// awaitBookUnits waits until agent's book holds a line for every unit named.
func (f *fakeStore) awaitBookUnits(ctx context.Context, t *testing.T, agent string, want ...string) []*storev1.StorePageLine {
	t.Helper()
	var lines []*storev1.StorePageLine
	held := map[string]bool{}
	if !f.awaitTaken(ctx, func() bool {
		lines = f.Book(agent)
		held = map[string]bool{}
		for _, line := range lines {
			if a := activityOf(line); a != nil {
				held[a.GetActivityId().GetValue()] = true
			}
		}
		for _, id := range want {
			if !held[id] {
				return false
			}
		}
		return true
	}) {
		t.Fatalf("book %s never held every unit %v within the deadline; it holds %v: %v",
			agent, want, sortedStrings(keysOf(held)), context.Cause(ctx))
	}
	return lines
}

// validateWriteBatchEnvelope is the store's own validation
// (zettel/protohelpers/storewrite, which shim-store's server refuses with),
// answering the offending field and the store's account, or "" when the
// request is well formed. It is the ENVELOPE only, exactly like the real
// store's: the frame inside a StoreEntry is routed by arm further down.
func validateWriteBatchEnvelope(req *storev1.WriteBatchRequest) (string, string) {
	if r := storewrite.ValidateWriteBatchRequest(req); r != nil {
		return r.Field, r.Detail
	}
	return "", ""
}

func (f *fakeStore) GetSidecarCursors(_ context.Context, req *connect.Request[storev1.GetSidecarCursorsRequest]) (*connect.Response[storev1.GetSidecarCursorsResponse], error) {
	f.mu.Lock()
	cursors := append([]*storev1.CursorState(nil), f.cursors...)
	f.mu.Unlock()

	if id := req.Msg.FileId; id != nil {
		filtered := cursors[:0]
		for _, cs := range cursors {
			if cs.GetFileId() == *id {
				filtered = append(filtered, cs)
			}
		}
		cursors = filtered
	}
	return connect.NewResponse(&storev1.GetSidecarCursorsResponse{
		Result: &storev1.GetSidecarCursorsResponse_Success{
			Success: &storev1.GetSidecarCursorsSuccess{Cursors: cursors},
		},
	}), nil
}

func (f *fakeStore) WriteBatch(_ context.Context, req *connect.Request[storev1.WriteBatchRequest]) (*connect.Response[storev1.WriteBatchResponse], error) {
	recorded := proto.Clone(req.Msg).(*storev1.WriteBatchRequest)

	f.mu.Lock()
	f.batches = append(f.batches, recorded)
	f.signalTaken()
	f.mu.Unlock()

	// THE FAKE VALIDATES WHAT THE REAL STORE VALIDATES (ruling R-S5). A fake
	// that accepts anything makes every subject running against it prove only
	// that the sidecar sent SOMETHING — a batch with an empty write_id, an
	// unset plane or a cursor naming no file would sail through here and fail
	// only in production. The rules are shim-store's own
	// validateWriteBatchRequest, restated in the vocabulary of what it refuses.
	if field, detail := validateWriteBatchEnvelope(req.Msg); field != "" {
		return connect.NewResponse(&storev1.WriteBatchResponse{
			Result: &storev1.WriteBatchResponse_Failure{
				Failure: &storev1.WriteBatchFailure{
					Detail: detail,
					Kind: &storev1.WriteBatchFailure_InvalidRequest{
						InvalidRequest: &storev1.WriteBatchInvalidRequest{Field: field},
					},
				},
			},
		}), nil
	}

	f.mu.Lock()
	f.acked = append(f.acked, recorded)
	f.recordCursorAdvance(recorded)
	f.recordShellRunClaims(recorded)
	f.signalTaken()
	f.mu.Unlock()
	return connect.NewResponse(&storev1.WriteBatchResponse{
		Result: &storev1.WriteBatchResponse_Success{Success: &storev1.WriteBatchSuccess{}},
	}), nil
}

func (f *fakeStore) WatchBashRun(context.Context, *connect.Request[storev1.WatchBashRunRequest], *connect.ServerStream[storev1.WatchBashRunResponse]) error {
	return connect.NewError(connect.CodeUnimplemented, errors.New("the fake store serves only the sidecar's two verbs"))
}

func (f *fakeStore) OpenAgentSession(context.Context, *connect.Request[storev1.OpenAgentSessionRequest]) (*connect.Response[storev1.OpenAgentSessionResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, errors.New("the fake store serves only the sidecar's two verbs"))
}

func (f *fakeStore) WatchAgentSession(context.Context, *connect.Request[storev1.WatchAgentSessionRequest], *connect.ServerStream[storev1.WatchAgentSessionResponse]) error {
	return connect.NewError(connect.CodeUnimplemented, errors.New("the fake store serves only the sidecar's two verbs"))
}

func (f *fakeStore) ReadAgentPage(context.Context, *connect.Request[storev1.ReadAgentPageRequest]) (*connect.Response[storev1.ReadAgentPageResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, errors.New("the fake store serves only the sidecar's two verbs"))
}

func (f *fakeStore) GetWorkflow(context.Context, *connect.Request[storev1.GetWorkflowRequest]) (*connect.Response[storev1.GetWorkflowResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, errors.New("the fake store serves only the sidecar's two verbs"))
}

func (f *fakeStore) GetLiveWork(context.Context, *connect.Request[storev1.GetLiveWorkRequest]) (*connect.Response[storev1.GetLiveWorkResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, errors.New("the fake store serves only the sidecar's two verbs"))
}

// GetShellRunClaims answers the claims on record for the asked spool ids.
func (f *fakeStore) GetShellRunClaims(_ context.Context, request *connect.Request[storev1.GetShellRunClaimsRequest]) (*connect.Response[storev1.GetShellRunClaimsResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	asked := map[string]bool{}
	for _, id := range request.Msg.GetVendorTaskIds() {
		asked[id] = true
	}
	var claims []*storev1.ShellRunClaimed
	for _, claim := range f.shellRunClaims {
		if asked[claim.GetClaim().GetVendorTaskId()] {
			claims = append(claims, claim)
		}
	}
	return connect.NewResponse(&storev1.GetShellRunClaimsResponse{
		Result: &storev1.GetShellRunClaimsResponse_Success{Success: &storev1.GetShellRunClaimsSuccess{Claims: claims}},
	}), nil
}

// GetRunSettlements answers the way the store does: a run is settled once a
// terminal for it is DURABLE. The record here is every batch this fake
// acknowledged, so a fresh sidecar pointed at the same fake sees exactly what
// an earlier one made durable.
func (f *fakeStore) GetRunSettlements(_ context.Context, request *connect.Request[storev1.GetRunSettlementsRequest]) (*connect.Response[storev1.GetRunSettlementsResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var landed []*storev1.StoreEntry
	for _, batch := range f.acked {
		landed = append(landed, batch.GetBatch().GetEntries()...)
	}
	ended := settlementtest.Ended(landed)
	var settled []*storev1.RunSettlement
	for _, run := range request.Msg.GetRunIds() {
		if settlement, ok := ended[run]; ok {
			settled = append(settled, settlement)
		}
	}
	return connect.NewResponse(&storev1.GetRunSettlementsResponse{
		Result: &storev1.GetRunSettlementsResponse_Success{Success: &storev1.GetRunSettlementsSuccess{Settled: settled}},
	}), nil
}

// GetLiveShellRunsAnnouncedBefore answers that the record holds no live shell
// from before the boot: every subject here launches after it, so the record
// has none to name.
func (f *fakeStore) GetLiveShellRunsAnnouncedBefore(_ context.Context, _ *connect.Request[storev1.GetLiveShellRunsAnnouncedBeforeRequest]) (*connect.Response[storev1.GetLiveShellRunsAnnouncedBeforeResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return connect.NewResponse(&storev1.GetLiveShellRunsAnnouncedBeforeResponse{
		Result: &storev1.GetLiveShellRunsAnnouncedBeforeResponse_Success{Success: &storev1.GetLiveShellRunsAnnouncedBeforeSuccess{}},
	}), nil
}

// recordShellRunClaims makes a batch's shell run claims durable, as the store
// commits them, each owned by the book holding its run's launching call (the
// store's GetShellRunClaims owner). A claim whose run no acknowledged line
// names yet is held unowned until one does. Called under f.mu.
func (f *fakeStore) recordShellRunClaims(req *storev1.WriteBatchRequest) {
	for _, claim := range req.GetBatch().GetShellRunClaims() {
		f.shellRunClaims = append(f.shellRunClaims, &storev1.ShellRunClaimed{
			Claim: proto.Clone(claim).(*storev1.ShellRunClaim),
			Owner: f.ownerOfUnitLocked(claim.GetRun().GetValue()),
		})
	}
}

// ownerOfUnitLocked answers the book holding the unit's line, or nil when no
// acknowledged line names it. Called under f.mu.
func (f *fakeStore) ownerOfUnitLocked(unit string) *conversationv1.AgentId {
	for _, b := range f.acked {
		for _, e := range b.GetBatch().GetEntries() {
			line := e.GetAgentUpdate().GetServeableFrame()
			if a := activityOf(line); a != nil && a.GetActivityId().GetValue() == unit && line.GetPageAgentId() != nil {
				return proto.Clone(line.GetPageAgentId()).(*conversationv1.AgentId)
			}
		}
	}
	return nil
}

func (f *fakeStore) AwaitAgentByVendorTask(context.Context, *connect.Request[storev1.AwaitAgentByVendorTaskRequest]) (*connect.Response[storev1.AwaitAgentByVendorTaskResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, errors.New("the fake store serves only the sidecar's two verbs"))
}

func (f *fakeStore) GetAgentByVendorTask(context.Context, *connect.Request[storev1.GetAgentByVendorTaskRequest]) (*connect.Response[storev1.GetAgentByVendorTaskResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, errors.New("the fake store serves only the sidecar's two verbs"))
}

func (f *fakeStore) GetDetachedWork(context.Context, *connect.Request[storev1.GetDetachedWorkRequest]) (*connect.Response[storev1.GetDetachedWorkResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, errors.New("the fake store serves only the sidecar's two verbs"))
}

func (f *fakeStore) GetPeerDelivery(context.Context, *connect.Request[storev1.GetPeerDeliveryRequest]) (*connect.Response[storev1.GetPeerDeliveryResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, errors.New("the fake store serves only the sidecar's two verbs"))
}

func (f *fakeStore) ListResidueShapes(context.Context, *connect.Request[storev1.ListResidueShapesRequest]) (*connect.Response[storev1.ListResidueShapesResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, errors.New("the fake store serves only the sidecar's two verbs"))
}

// signalTaken wakes every awaitTaken. The caller holds mu, and has already
// recorded what the signal is for.
func (f *fakeStore) signalTaken() {
	close(f.taken)
	f.taken = make(chan struct{})
}

// awaitTaken waits until HOLDS answers true, asking again each time the fake
// has taken a batch, and answers whether it did before CTX ended.
//
// THE SIGNAL IS TAKEN BEFORE THE QUESTION IS ASKED, so a batch recorded between
// the two is asked about again and never slept through.
func (f *fakeStore) awaitTaken(ctx context.Context, holds func() bool) bool {
	for {
		f.mu.Lock()
		taken := f.taken
		f.mu.Unlock()
		if holds() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-taken:
		}
	}
}

// awaitStoredCursor waits until the fake answers a cursor for path at or past
// offset to a client that asks over its socket, and asks only when a batch was
// taken.
func (f *fakeStore) awaitStoredCursor(ctx context.Context, t *testing.T, path string, offset int64) {
	t.Helper()
	if !f.awaitTaken(ctx, func() bool {
		cs := cursorByPath(ctx, t, f.Client, path)
		return cs != nil && cs.GetOffset() >= offset
	}) {
		t.Fatalf("cursor for %s never reached offset %d within the deadline: %v", path, offset, context.Cause(ctx))
	}
}

// AckedBatches returns only the batches the fake made durable.
func (f *fakeStore) AckedBatches() []*storev1.WriteBatchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*storev1.WriteBatchRequest(nil), f.acked...)
}

func (f *fakeStore) Batches() []*storev1.WriteBatchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*storev1.WriteBatchRequest(nil), f.batches...)
}

func (f *fakeStore) BatchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.batches)
}

// ---------------------------------------------------------------------------
// Reading store.v1 envelopes. Every accessor goes through the generated getters
// so a field rename in the proto breaks compilation rather than an assertion.
// ---------------------------------------------------------------------------

func entriesOf(batches []*storev1.WriteBatchRequest) []*storev1.StoreEntry {
	var out []*storev1.StoreEntry
	for _, b := range batches {
		out = append(out, b.GetBatch().GetEntries()...)
	}
	return out
}

// ---------------------------------------------------------------------------
// Reading conversation.v1 facts out of a page line.
// ---------------------------------------------------------------------------

func frameOf(line *storev1.StorePageLine) *conversationv1.AgentFrame {
	return line.GetAgentItem().GetAgentFrame()
}

func activityOf(line *storev1.StorePageLine) *conversationv1.AgentActivity {
	return frameOf(line).GetUpdate().GetActivity()
}

// ---------------------------------------------------------------------------
// The sidecar's structured log.
// ---------------------------------------------------------------------------

// logRecord mirrors the sidecar's canonical JSON record. `context` holds the
// correlation keys (file_id, path, offset, write_id, agent_id, ...).
type logRecord struct {
	Timestamp       string         `json:"timestamp"`
	Runtime         string         `json:"runtime"`
	PID             int            `json:"pid"`
	Level           string         `json:"level"`
	Verbosity       string         `json:"verbosity"`
	Operation       string         `json:"operation"`
	Message         string         `json:"message"`
	WorkspaceDir    string         `json:"workspace_dir"`
	WorkspaceID     string         `json:"workspace_id"`
	ClaudeSessionID string         `json:"claude_session_id"`
	RequestID       string         `json:"request_id"`
	Context         map[string]any `json:"context"`
}

// readLog parses the sidecar log STRICTLY: every non-empty line must be a JSON
// object, because the contract is JSONL and a stray plain-text line is a defect.
//
// THE LOG AND ITS WARNINGS FILE ARE ONE LOG: the sidecar writes every warn and
// error record only to the warnings file (proto/vocab/log-warnings-sink.json),
// so both are read and merged in timestamp order.
func readLog(t *testing.T, path string) []logRecord {
	t.Helper()
	out := append(readLogFile(t, path), readLogFile(t, sharedlogging.WarningsPath(path))...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Timestamp < out[j].Timestamp })
	if value, ok := clientLogsByGlobalPath.Load(path); ok {
		out = append(out, value.(*fakeClientLog).recordsSnapshot()...)
	}
	return out
}

func readLogFile(t *testing.T, path string) []logRecord {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("read sidecar log %s: %v", path, err)
	}
	var out []logRecord
	for i, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec logRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("sidecar log line %d is not JSON: %v\n%s", i+1, err, line)
		}
		out = append(out, rec)
	}
	return out
}

// ---------------------------------------------------------------------------
// Small assertion helpers.
// ---------------------------------------------------------------------------

// The context is a child of the test's FAULT LATCH (faultFor), so every wait
// on it ends the moment a sidecar the test started exits unasked, with the
// exit as its cause (context.Cause), rather than at waitBudget.
func testContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(faultFor(t).ctx, waitBudget)
}

// testFault is one test's fault latch: closed, with its cause, when a process
// the test started fails in a way no wait of the test can outlast (the zettel-tests
// skill, "Synchronization: events, never time").
type testFault struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
}

// testFaults is every running test's latch.
var testFaults sync.Map

// faultFor answers t's fault latch, made at its first use and released when t
// ends.
func faultFor(t *testing.T) *testFault {
	ctx, cancel := context.WithCancelCause(context.Background())
	v, loaded := testFaults.LoadOrStore(t, &testFault{ctx: ctx, cancel: cancel})
	if loaded {
		cancel(nil)
		return v.(*testFault)
	}
	t.Cleanup(func() {
		testFaults.Delete(t)
		cancel(context.Canceled)
	})
	return v.(*testFault)
}

// waitLatched reaps CMD, which WHAT names, into DONE, closing t's fault latch
// with the exit and OUTPUT when the process left without STOPPED set.
func waitLatched(t *testing.T, what string, cmd *exec.Cmd, stopped *atomic.Bool, output fmt.Stringer, done chan<- error) {
	err := cmd.Wait()
	if !stopped.Load() {
		faultFor(t).close(t, fmt.Errorf("%s exited unasked (%v); its output:\n%s", what, err, output))
	}
	done <- err
}

// close closes the latch with CAUSE, saying so in t's log at once: a wait
// whose own message names only its deadline still shows what ended it.
func (f *testFault) close(t *testing.T, cause error) {
	t.Logf("fault latch closed: %v", cause)
	f.cancel(cause)
}

func sortedStrings(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// Vendor-record mutators. Every one of them re-points a REAL fixture; none
// invents a record shape.
// ---------------------------------------------------------------------------

// awaitCursorInBatches waits until the sidecar has DURABLY advanced its cursor
// for path to at least offset — the file-plane statement that everything up to
// that byte has been read and handed over.
//
// IT COUNTS ONLY ACKED BATCHES. A refused WriteBatch committed nothing, so a
// cursor inside one is an offer the store rejected; waiting on those made every
// "and then it wrote" assertion satisfiable by a write that FAILED, which is how
// a suite that refuses the first writes could sail past the retry it meant to
// observe.
func awaitCursorInBatches(ctx context.Context, t *testing.T, f *fakeStore, path string, offset int64) {
	t.Helper()
	var last *storev1.CursorState
	if !f.awaitTaken(ctx, func() bool {
		last = latestCursorFor(f.AckedBatches(), path)
		return last != nil && last.GetOffset() >= offset
	}) {
		t.Fatalf("the sidecar never durably advanced its cursor for %s to %d (last: %v) within the deadline: %v", path, offset, last, context.Cause(ctx))
	}
}

// latestCursorFor answers the newest cursor advance a producer offered for a
// path, or nil when it offered none.
func latestCursorFor(batches []*storev1.WriteBatchRequest, path string) *storev1.CursorState {
	var out *storev1.CursorState
	for _, b := range batches {
		cs := b.GetBatch().GetCursorAdvance()
		if cs == nil || !samePath(cs.GetPath(), path) {
			continue
		}
		if out == nil || cs.GetOffset() > out.GetOffset() {
			out = cs
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Helper self-tests. These exercise the harness itself — never the sidecar —
// so a fixture-shaping bug fails here rather than as a confusing subject
// failure.
// ---------------------------------------------------------------------------

// TestTheCapturedTranscriptStillCarriesItsExpectedUnits guards the constants the
// transcript subject asserts against: a re-capture that changed them must fail
// here, loudly, rather than as a mystifying page-order failure.
func TestTheCapturedTranscriptStillCarriesItsExpectedUnits(t *testing.T) {
	t.Parallel()
	// Arrange.
	captured := loadCapturedSession(t)
	joined := strings.Join(captured.Lines, "\n")

	// Act + Assert.
	for _, want := range []string{
		capturedResponse1, capturedResponse2,
		capturedBashCall1, capturedBashCall2,
		capturedSpoolTask1,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("the captured transcript no longer carries %q; the subject constants are stale", want)
		}
	}
}

// TestGrowingFileReportsTheOffsetEachRecordStartedAt asserts the harness's own
// offset accounting, which every cursor assertion rests on.
func TestGrowingFileReportsTheOffsetEachRecordStartedAt(t *testing.T) {
	t.Parallel()
	// Arrange.
	g := newGrowingFile(t, filepath.Join(t.TempDir(), "grow.jsonl"))

	// Act.
	first := g.AppendLine(`{"a":1}`)
	second := g.AppendLine(`{"b":2}`)

	// Assert.
	if first != 0 {
		t.Errorf("the first record started at %d, wanted 0", first)
	}
	if want := int64(len(`{"a":1}`) + 1); second != want {
		t.Errorf("the second record started at %d, wanted %d", second, want)
	}
	if want := second + int64(len(`{"b":2}`)+1); g.Offset() != want {
		t.Errorf("the file's offset is %d, wanted %d", g.Offset(), want)
	}
}

// TestVendorTreeMatchesTheDiscoveredPathShapes holds the harness's transcript
// path to the shape discovery globs for (internal/discover/discover.go):
//
//	<config root>/projects/<project>/<session>.jsonl
func TestVendorTreeMatchesTheDiscoveredPathShapes(t *testing.T) {
	t.Parallel()
	// Arrange.
	tree := newVendorTree(t)
	project, session := "-work-layout-probe", "0e0e0e0e-0e0e-40e0-80e0-0e0e0e0e0e0e"

	// Act.
	got := tree.sessionPath(project, session)

	// Assert.
	if want := filepath.Join(tree.Root, "projects", project, session+".jsonl"); got != want {
		t.Fatalf("the harness writes a transcript at\n  %s\nbut discovery globs for\n  %s", got, want)
	}
}

// The four units the captured transcript's two API responses produce.
//
// Each assistant block is its OWN unit (agent_activity.proto: "An assistant
// message arrives as SEVERAL block units"). A tool call's unit is identified by
// the vendor's tool_use_id; every other block's is <message.id>:<block ordinal>.
//
// THE ORDINAL IS THE BLOCK'S POSITION WITHIN THE API MESSAGE, counted in FILE
// ORDER across every transcript line sharing one `message.id`, and reset when
// the id changes. The vendor writes one block per line, so a message split over
// three lines yields ordinals 0, 1, 2 — and a tool_use block CONSUMES an
// ordinal even though it is identified by its tool_use_id instead. `usage` and
// `effort` ride ordinal 0 alone.
//
// Both captured messages are thinking-then-tool_use, so their thinking units
// are ordinal 0.
const (
	capturedResponse1  = "msg_011CdwKJSPRurr1J5dkq3UTJ"
	capturedResponse2  = "msg_011CdwKKaU8iPheLaxxxiqX2"
	capturedThinking1  = capturedResponse1 + ":0"
	capturedThinking2  = capturedResponse2 + ":0"
	capturedBashCall1  = "toolu_01HhE2ReMxc7nhxD3LsRs53L"
	capturedBashCall2  = "toolu_01BkZUVG3kLG2cH5A2zWBzSx"
	capturedSpoolTask1 = "bbkqcvn8k"
)

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
}
