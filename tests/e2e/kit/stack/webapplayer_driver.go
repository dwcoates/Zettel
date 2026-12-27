package stack

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"zettel/daemon/integration/grantedclock"
	"zettel/daemon/integration/harness"
	"zettel/e2e/kit"
	workspacev1 "zettel/proto/workspace/v1"
)

// WebappLayerHandoverTimeout bounds what is left of the layer's child once its
// page says it is ready for the handover: a merge-free deploy, the incumbent
// re-execing itself, a second real zettel's full boot, the adoption
// rendezvous, the `transferred` push the page waits on, and vitest's exit.
//
// THE PAGE HAS NO BOUND OF ITS OWN FOR IT (DRIVEN_TEST_MS in
// `src/webapp/test/webapp-layer/drive.ts`): it waits on the attach alone, and what
// ends a wait that never comes is the Go side, which bounds each step of the
// handover on `harness.HandoverChainTimeout` and then the child's exit on this,
// both in granted time. The page's own 15s counted wall time over the same
// chain, and failed two merge gates on 2026-12-24 whose handover the Go side
// was still inside its bounds for.
const WebappLayerHandoverTimeout = 60 * time.Second

// wlColdCollectBound is how long a cold vitest child may take to transform and
// collect the module graph its page imports. MEASURED 2026-10-14: 17.0s on an
// idle host, 26.4s inside a full run at the default I/O tier; just over twice
// the loaded figure.
const wlColdCollectBound = 55 * time.Second

// WebappLayerColdMountTimeout bounds a COLD vitest child's boot up to its
// page's mount: npm, node, vite's cold transform and collect of the module
// graph (wlColdCollectBound), then the page's own boot (kit.WlBootBudget). A
// full gate run (2026-10-17) collected in 41s.
const WebappLayerColdMountTimeout = wlColdCollectBound + kit.WlBootBudget

// WebappLayerAsksTimeout bounds the page's two answered asks, from its mount
// to its ready marker: a turn and a press (TURN_BUDGET_MS and
// COMPOSER_READY_BUDGET_MS in drive.ts, 5s each) for each ask, and one more
// turn budget (5s) for the marker's own waits. The page has no bound of its
// own for them either; it says each wait as it begins, so the child's last
// output names what a hung ask never drew.
const WebappLayerAsksTimeout = 25 * time.Second

// npmOnce/npmBin resolve `npm` once per run, the same shape requireNode uses.
var (
	npmOnce sync.Once
	npmBin  string
	npmErr  error
)

// WlRequireNPM answers the `npm` binary on PATH, failing the calling test
// loudly if there is none (a skip only under the opt-out; see
// precondition_test.go).
func WlRequireNPM(t *testing.T) string {
	t.Helper()
	npmOnce.Do(func() {
		npmBin, npmErr = exec.LookPath("npm")
	})
	if npmErr != nil {
		requireDependency(t, "tests/e2e/webapp-layer: npm not found on PATH; the webapp layer needs it to run the vitest child")
	}
	return npmBin
}

// WlRequireWebappDeps answers the webapp directory, failing the calling test
// loudly when its node_modules is absent.
//
// THE HARNESS INSTALLS NOTHING, exactly as main_test.go's own builders do not:
// a network `npm ci` inside an e2e test is not this suite's business, so the
// failure names the command and directory that supply the prerequisite instead
// of running it. It is a failure rather than a skip for the reason vitest's own
// webapp-layer config states: a run that found nothing must never look like a
// pass (precondition_test.go carries the opt-out). (The webapp's own `pretest` hooks self-bootstrap; the layer's
// `test:webapp-layer` script deliberately has no such hook.)
func WlRequireWebappDeps(t *testing.T) string {
	t.Helper()
	webappDir := filepath.Join(Repo.repoDir, "src", "webapp")
	if _, err := os.Stat(webappDir); err != nil {
		requireDependency(t, "tests/e2e/webapp-layer: webapp not found at %s: %v", webappDir, err)
	}
	if _, err := os.Stat(filepath.Join(webappDir, "node_modules")); err != nil {
		requireDependency(t, "tests/e2e/webapp-layer: %s/node_modules is absent; run `npm ci --prefix %s` first",
			webappDir, webappDir)
	}
	wlRequireWebappWritable(t, webappDir)
	return webappDir
}

// wlRequireWebappWritable fails the calling test, by name and before a world
// is built, when the vitest child could not write what it must write.
//
// WHY THIS EXISTS, and it is a defect this suite already paid for once. The
// e2e sandbox (removed 2026-11-13) linked `src/webapp/node_modules` at a
// READ-ONLY image layer (the trees were baked once and shared, because
// materializing them per run cost ~730 MiB of tmpfs and OOM-killed concurrent
// sandboxes). Vite's default `cacheDir` is `node_modules/.vite`, so
// vitest's first act failed with a filesystem error and every page file of
// this layer went red inside the container, while staying green on the host,
// each naming the symptom and none the cause.
//
// The cache now lives in the webapp package directory instead
// (src/webapp/vite-cache.ts; src/webapp/test/vite-cache.test.ts holds every config to
// it). That directory being writable is what the whole layer rests on, so it
// is CHECKED HERE rather than assumed: if it stops being writable — a
// read-only mount, a staging change, a checkout that links the package
// directory — the run says the layer cannot run, instead of failing somewhere
// deep in a node process.
//
// It is a hard failure, never a skip and never the missing-dependency opt-out:
// no command the reader could run supplies this, and a layer that could not
// run must never read as one that did.
func wlRequireWebappWritable(t *testing.T, webappDir string) {
	t.Helper()
	if err := kit.WlWebappWritable(webappDir); err != nil {
		t.Fatalf("tests/e2e/webapp-layer: THE WEBAPP LAYER CANNOT RUN HERE.\n"+
			"  %v\n"+
			"  vite and vitest keep their cache in that directory (src/webapp/vite-cache.ts),\n"+
			"  so the vitest child cannot start and nothing of this layer would be exercised.\n"+
			"  A read-only working copy looks like this: check the permissions on the checkout.", err)
	}
}

// WlChildEnv is the environment one vitest child is handed: the gate, the
// daemon's own published address, the workspace the page is addressed to, and
// the webapp build the daemon serves.
func WlChildEnv(t *testing.T, w *World, ws *workspacev1.WorkspaceRef) []string {
	t.Helper()
	if w.Addr == "" {
		t.Fatal("tests/e2e/webapp-layer: the daemon published no address to hand the webapp")
	}
	return append(os.Environ(),
		"ZETTEL_WEBAPP_LAYER=1",
		"ZETTEL_E2E_DAEMON_URL=http://"+w.Addr,
		"ZETTEL_E2E_WORKSPACE_ID="+ws.GetId(),
		"ZETTEL_E2E_WORKSPACE_DIR="+ws.GetDir(),
		// The build the daemon's served dist names, which the page states as
		// its own through its entry tag: a page stating any other build is
		// one a deploy would push a reload.
		"ZETTEL_E2E_WEBAPP_BUILD="+harness.FakeWebappEntry,
		// The same standing tripwire the vitest config sets, in case the child
		// is ever run through a different script: the vendor in this chain is
		// the fake SDK inside the real shim, never a network one.
		"ZETTEL_FORBID_VENDOR_CALLS=1",
		// vitest's own CI mode: no watch, no interactive reporter.
		"CI=1",
	)
}

// WlChild is a vitest child still running: the Go side acts WHILE its page is
// mounted.
type WlChild struct {
	t    *testing.T
	cmd  *exec.Cmd
	done chan error
	// file names the page file this child runs, and started is when it was
	// spawned, so WaitFor can report the CHILD'S OWN WALL on every run, green
	// or red: the measurement a bound on the child is derived from. vitest's
	// own `Duration` line excludes the npm wrapper, node's own boot and the
	// pool's teardown.
	file     string
	started  time.Time
	tailOnly struct {
		sync.Mutex
		lines []string
	}
}

// WlStartVitest starts the layer's vitest project as a child of this test and
// answers the running child, its output already being mirrored into the test
// log.
func WlStartVitest(t *testing.T, npm, webappDir, vitestFile string, env []string) (*WlChild, error) {
	t.Helper()

	// The file filter is positional after `--`: one step drives one
	// page file, never the whole layer.
	cmd := exec.Command(npm, "run", "--silent", "test:webapp-layer", "--",
		filepath.Join("test", "webapp-layer", vitestFile))
	cmd.Dir = webappDir
	cmd.Env = env
	// THE CHILD LEADS ITS OWN PROCESS GROUP, so a kill reaches the whole tree.
	// `npm run` is a wrapper: it spawns vitest, which spawns a POOL of node
	// workers. Signalling cmd.Process alone signals npm and nothing else, and
	// every worker is reparented to init and keeps running — CPU-bound, on a
	// box that is by then running the rest of a `-parallel 8` suite. Its own
	// group is what makes wlKillTree's negative-pid kill possible.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("vitest stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("vitest stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting `npm run test:webapp-layer` in %s: %w", webappDir, err)
	}

	child := &WlChild{t: t, cmd: cmd, done: make(chan error, 1), file: vitestFile, started: time.Now()}
	// UNCONDITIONAL, so no path out of this test leaves a worker pool behind:
	// the Go side failing its own assertion, a t.Fatal on the way to Wait, a
	// panic, or the bound firing. Killing an already-exited group is a no-op
	// (ESRCH), which is exactly what the ordinary path wants.
	t.Cleanup(child.killTree)
	tail := &child.tailOnly

	var mirrored sync.WaitGroup
	mirror := func(name string, r io.Reader) {
		defer mirrored.Done()
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			t.Logf("webapp-layer %s | %s", name, line)
			tail.Lock()
			tail.lines = append(tail.lines, line)
			if len(tail.lines) > wlTailLines {
				tail.lines = tail.lines[len(tail.lines)-wlTailLines:]
			}
			tail.Unlock()
		}
	}
	mirrored.Add(2)
	go mirror("out", stdout)
	go mirror("err", stderr)

	go func() {
		mirrored.Wait()
		child.done <- cmd.Wait()
	}()

	return child, nil
}

// WaitFor awaits the child's exit within bound and answers its failure (if
// any). The exit is awaited on its own channel, never a sleep, and a timeout
// kills the child rather than leaking a vitest that outlives the test. The
// bound is the caller's because only the caller knows what its child does.
func (c *WlChild) WaitFor(bound time.Duration) error {
	c.t.Helper()
	tail := &c.tailOnly
	// THE BOUND IS GRANTED TIME (grantedclock): on 2026-10-22 two layer files
	// ran past their wall bounds on a host carrying a second full run.
	expired, stop := grantedclock.WithBound(context.Background(), bound)
	defer stop()
	select {
	case waitErr := <-c.done:
		wall := time.Since(c.started)
		c.t.Logf("tests/e2e/webapp-layer: %s child wall %s (bound %s)", c.file, wall.Round(time.Millisecond), bound)
		if waitErr == nil {
			return nil
		}
		tail.Lock()
		defer tail.Unlock()
		return fmt.Errorf("vitest exited %v; last output:\n%s", waitErr, strings.Join(tail.lines, "\n"))
	case <-expired.Done():
		// The child is killed, not abandoned: a leaked vitest holds this
		// daemon's streams open and the world's teardown would then observe
		// state the test never caused. THE WHOLE GROUP GOES, not the npm
		// wrapper alone — see killTree.
		c.killTree()
		tail.Lock()
		defer tail.Unlock()
		c.t.Logf("tests/e2e/webapp-layer: %s child wall EXCEEDED the %s bound", c.file, bound)
		return fmt.Errorf("vitest did not exit within %s; last output:\n%s",
			bound, strings.Join(tail.lines, "\n"))
	}
}

// Kill stops a still-running child, for the Go side failing before the page's
// own assertions could conclude. A killed child's output is already in the
// test log.
func (c *WlChild) Kill() { c.killTree() }

// killTree SIGKILLs the child's whole process group.
//
// `npm run` is a wrapper around vitest, and vitest runs its files in a POOL of
// forked node workers. Killing cmd.Process kills npm and leaves every one of
// those workers alive, reparented to init, spinning on a box that is still
// running the rest of a `-parallel 8` suite — the load that then expires
// bounds in unrelated tests. WlStartVitest puts the child in its own group
// precisely so the negative pid below reaches all of them.
//
// Idempotent and quiet on an already-dead group: ESRCH is the ordinary answer
// on the clean path, where the child exited on its own and this runs at
// cleanup. Any OTHER error is a fault to report, never one to swallow.
func (c *WlChild) killTree() {
	if c.cmd.Process == nil {
		return
	}
	// The group id IS the child's pid: Setpgid with no Pgid makes the child a
	// group leader.
	pgid := c.cmd.Process.Pid
	err := syscall.Kill(-pgid, syscall.SIGKILL)
	switch {
	case err == nil, errors.Is(err, syscall.ESRCH):
		return
	case errors.Is(err, syscall.EPERM):
		// DARWIN ANSWERS EPERM FOR A GROUP HOLDING A ZOMBIE: a worker that
		// exited and launchd has not reaped yet cannot be signalled, and the
		// group-wide kill then reports the whole group refused (measured in a
		// loaded e2e run, 2026-10-03, after a vitest child had exited on its
		// own). What matters is that
		// no LIVING member survives, so each one is killed by pid and any
		// failure there is reported.
		live, listErr := wlLiveGroupMembers(pgid)
		if listErr != nil {
			c.t.Errorf("killing the vitest process group %d: %v, and its members could not be listed: %v", pgid, err, listErr)
			return
		}
		for _, pid := range live {
			if killErr := syscall.Kill(pid, syscall.SIGKILL); killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
				c.t.Errorf("killing vitest process %d of group %d: %v (it may still be running)", pid, pgid, killErr)
			}
		}
	default:
		c.t.Errorf("killing the vitest process group %d: %v (its worker pool may still be running)", pgid, err)
	}
}

// wlLiveGroupMembers answers the members of process group PGID that are not
// zombies, read from ps.
func wlLiveGroupMembers(pgid int) ([]int, error) {
	out, err := exec.Command("ps", "-A", "-o", "pid=,pgid=,stat=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	return kit.WlParseLiveGroupMembers(string(out), pgid)
}

// wlTailLines is how much of the child's output a failure quotes inline. The
// full stream is already in the test log via t.Logf; this is the excerpt that
// rides the failure message itself.
const wlTailLines = 40
