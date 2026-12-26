package readyworktrees

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/gitclient"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/clock/clocktest"
)

// tip is what every ref of the fake git names until a test moves it.
const tip = "commit-1"

// fakeGit is the leaf over plain directories: a tree is a directory whose `.git`
// file holds the tree's id, as git's names its admin directory.
type fakeGit struct {
	mu sync.Mutex
	// calls are the calls made, in order, as "method arg arg".
	calls []string
	// facts is what CheckoutFacts answers for any ref.
	facts gitclient.CheckoutFacts
	// fail fails a method by name; dirty are the ids somebody wrote in.
	fail  map[string]error
	dirty map[string]bool
	// during runs inside a method by name, after it is recorded.
	during map[string]func(ctx context.Context)
	// locked are the ids of the ready trees nobody was handed.
	locked map[string]bool
	// branches are the branches that stand, and on the one each tree is on, by
	// id.
	branches map[string]bool
	on       map[string]string
	// registered are the directories git holds a worktree at.
	registered map[string]bool
}

func newFakeGit() *fakeGit {
	return &fakeGit{facts: gitclient.CheckoutFacts{Commit: tip, Settings: "s"}, fail: map[string]error{}, dirty: map[string]bool{},
		during: map[string]func(context.Context){}, locked: map[string]bool{}, branches: map[string]bool{"main": true}, on: map[string]string{}, registered: map[string]bool{}}
}

// call records METHOD with ARGS, runs what the test arranged inside it, and
// answers its arranged failure, or the end of CTX.
func (g *fakeGit) call(ctx context.Context, method string, args ...string) error {
	g.mu.Lock()
	g.calls = append(g.calls, strings.Join(append([]string{method}, args...), " "))
	during, err := g.during[method], g.fail[method]
	g.mu.Unlock()
	if during != nil {
		during(ctx)
	}
	if err != nil {
		return err
	}
	return ctx.Err()
}

// made is how often METHOD was called.
func (g *fakeGit) made(method string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, call := range g.calls {
		if name, _, _ := strings.Cut(call, " "); name == method {
			n++
		}
	}
	return n
}

func (g *fakeGit) CreateWorktree(ctx context.Context, repoDir, branch, baseRef, dir string) error {
	if err := g.call(ctx, "create", repoDir, branch, baseRef, dir); err != nil {
		return err
	}
	return os.MkdirAll(dir, 0o755)
}

func (g *fakeGit) RestoreWorktree(ctx context.Context, repoDir, dir, branch string) error {
	if err := g.call(ctx, "restore", repoDir, dir, branch); err != nil {
		return err
	}
	return os.MkdirAll(dir, 0o755)
}

func (g *fakeGit) CheckoutFacts(ctx context.Context, repoDir, ref string) (gitclient.CheckoutFacts, error) {
	if err := g.call(ctx, "facts", repoDir, ref); err != nil {
		return gitclient.CheckoutFacts{}, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.facts, nil
}

func (g *fakeGit) AddReadyWorktree(ctx context.Context, repoDir, dir, commit string) error {
	// A killed add leaves what it wrote.
	if err := errors.Join(os.MkdirAll(dir, 0o755), os.WriteFile(filepath.Join(dir, ".git"), []byte(filepath.Base(dir)), 0o644)); err != nil {
		return err
	}
	g.mu.Lock()
	g.locked[filepath.Base(dir)] = true
	g.mu.Unlock()
	return g.call(ctx, "add", repoDir, dir, commit)
}

func (g *fakeGit) RefreshReadyWorktree(ctx context.Context, dir, commit string) error {
	return g.call(ctx, "refresh", dir, commit)
}

func (g *fakeGit) SwitchToNewBranch(ctx context.Context, _, dir, branch, baseRef string) error {
	if err := g.call(ctx, "switch-new", dir, branch, baseRef); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.branches[branch] {
		return fmt.Errorf("fatal: a branch named '%s' already exists", branch)
	}
	g.branches[branch], g.on[filepath.Base(dir)] = true, branch
	return nil
}

func (g *fakeGit) SwitchToBranch(ctx context.Context, dir, branch string) error {
	if err := g.call(ctx, "switch", dir, branch); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.on[filepath.Base(dir)] = branch
	return nil
}

func (g *fakeGit) MoveReadyWorktree(ctx context.Context, repoDir, from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	// The failure a test arranges is one git answers after its rename.
	return g.call(ctx, "move", repoDir, from, to)
}

func (g *fakeGit) HandOverReadyWorktree(dir string) error {
	if err := g.call(context.Background(), "hand-over", dir); err != nil {
		return err
	}
	return g.unlock(dir)
}

func (g *fakeGit) FinishReadyWorktreeMove(dir string) error {
	if err := g.call(context.Background(), "finish", dir); err != nil {
		return err
	}
	return g.unlock(dir)
}

func (g *fakeGit) unlock(dir string) error {
	id, err := os.ReadFile(filepath.Join(dir, ".git"))
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.locked, string(id))
	return err
}

func (g *fakeGit) ReadyWorktreeAt(dir, id string) (bool, error) {
	g.mu.Lock()
	err := g.fail["at"]
	g.mu.Unlock()
	if err != nil {
		return false, err
	}
	held, err := os.ReadFile(filepath.Join(dir, ".git"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return string(held) == id, err
}

func (g *fakeGit) RemoveReadyWorktree(ctx context.Context, repoDir, dir string) error {
	if err := g.call(ctx, "remove", repoDir, dir); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func (g *fakeGit) ReadyWorktreeUntouched(ctx context.Context, dir string) (bool, error) {
	if err := g.call(ctx, "clean", dir); err != nil {
		return false, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.dirty[filepath.Base(dir)], nil
}

func (g *fakeGit) OnBranch(ctx context.Context, dir, branch string) (bool, error) {
	if err := g.call(ctx, "on-branch", dir, branch); err != nil {
		return false, err
	}
	id, err := os.ReadFile(filepath.Join(dir, ".git"))
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.on[string(id)] == branch, err
}

func (g *fakeGit) DeleteBranch(ctx context.Context, repoDir, branch string) error {
	if err := g.call(ctx, "delete-branch", repoDir, branch); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.branches, branch)
	return nil
}

// WorktreeRegistered is read beside CheckoutFacts, so it is not among calls,
// whose order the tests compare.
func (g *fakeGit) WorktreeRegistered(_ context.Context, _, dir string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.registered[dir], g.fail["registered"]
}

// fakeDB is the registry: one repository, with the workspaces a test arranges.
type fakeDB struct {
	mu sync.Mutex
	// forgotten turns true once a test lets every repository go.
	forgotten  bool
	repos      []workspacestate.Repository
	workspaces []workspacestate.Workspace
	reposErr   error
	spacesErr  error
}

func (d *fakeDB) ListRepositories(context.Context) ([]workspacestate.Repository, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.forgotten {
		return nil, d.reposErr
	}
	return d.repos, d.reposErr
}

// forget lets every repository go, as the registry's delete does.
func (d *fakeDB) forget() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.forgotten = true
}

// failRepos makes every later read of the repositories fail.
func (d *fakeDB) failRepos(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reposErr = err
}

func (d *fakeDB) ListWorkspaces(context.Context) ([]workspacestate.Workspace, error) {
	return d.workspaces, d.spacesErr
}

// fakeMetrics counts the events.
type fakeMetrics struct {
	mu     sync.Mutex
	counts map[Event]int
	// told, when set, is told each event once it is counted.
	told func(Event)
}

func (m *fakeMetrics) CountReadyWorktree(event Event) {
	m.mu.Lock()
	m.counts[event]++
	told := m.told
	m.mu.Unlock()
	if told != nil {
		told(event)
	}
}

// now is the instant every test runs at.
var now = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

// harness is a pool over one repository in use, on the disk of the test's own.
type harness struct {
	t       *testing.T
	p       *Pool
	git     *fakeGit
	db      *fakeDB
	metrics *fakeMetrics
	logs    *dlog.TestSurfaces
	clock   *clocktest.Fake
	repo    string
	parent  string
	home    string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	root := t.TempDir()
	h := &harness{t: t, git: newFakeGit(), metrics: &fakeMetrics{counts: map[Event]int{}}, logs: dlog.NewTestSurfaces(), clock: clocktest.NewFake(t, now),
		repo: filepath.Join(root, "repo"), parent: filepath.Join(root, "repo-worktrees"), home: filepath.Join(root, "repo-worktrees", ".zettel-ready")}
	for _, dir := range []string{filepath.Join(h.repo, ".git"), h.parent} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.db = &fakeDB{repos: []workspacestate.Repository{{ID: "r1", Dir: h.repo, DefaultBranch: "main"}},
		workspaces: []workspacestate.Workspace{{ID: "w1", Repo: "r1", CreatedAt: now.Add(-time.Hour)}}}
	h.p = h.pool()
	return h
}

// pool builds another pool over the same repository, as a second daemon's.
func (h *harness) pool() *Pool {
	h.t.Helper()
	p, err := New(Deps{DB: h.db, Git: h.git, Begin: func() <-chan struct{} { return begun }, Count: DefaultCount, Bound: time.Minute,
		Clock: h.clock, Metrics: h.metrics, Log: h.logs})
	if err != nil {
		h.t.Fatalf("New: %v", err)
	}
	return p
}

// begun is a begin latch already closed.
var begun = func() <-chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

// filled is a harness whose repository has its ready worktrees.
func filled(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.p.keepAll(context.Background())
	if ids := h.ids(stateReady); len(ids) != DefaultCount {
		t.Fatalf("ready = %v, want %d", ids, DefaultCount)
	}
	h.git.calls = nil
	return h
}

// empty removes every ready tree.
func (h *harness) empty() {
	h.t.Helper()
	if err := h.p.drain(context.Background(), h.repo, h.home, "the test wants none"); err != nil {
		h.t.Fatal(err)
	}
}

// ids are the ids of the trees in STATE; a taken one's goes on with the
// directory it is headed for.
func (h *harness) ids(state string) []string {
	h.t.Helper()
	ids, err := idsIn(h.home, state)
	if err != nil {
		h.t.Fatal(err)
	}
	return ids
}

// dir is the directory of a workspace NAME.
func (h *harness) dir(name string) string { return filepath.Join(h.parent, name) }

// create makes the worktree of a new branch NAME.
func (h *harness) create(name string) (Origin, error) {
	return h.p.Create(context.Background(), h.repo, name, "main", h.dir(name))
}

// deadTake leaves a take of the workspace NAME's directory whose daemon died
// before its move.
func (h *harness) deadTake(name string) *tree {
	h.t.Helper()
	dead := h.liveTake(name)
	if err := dead.release(); err != nil {
		h.t.Fatal(err)
	}
	return dead
}

// liveTake is a take of the workspace NAME's directory still at work, not yet
// at its move.
func (h *harness) liveTake(name string) *tree {
	h.t.Helper()
	live, err := claimAny(h.home, takenFor(h.dir(name)))
	if err != nil || live == nil {
		h.t.Fatalf("claimAny = %v, %v", live, err)
	}
	live.To = h.dir(name)
	if err := live.write(); err != nil {
		h.t.Fatal(err)
	}
	return live
}

// leftovers are the entries of the ready directory beyond the use stamp and the
// ready trees with their state.
func (h *harness) leftovers() []string {
	h.t.Helper()
	entries, err := os.ReadDir(h.home)
	if err != nil {
		h.t.Fatal(err)
	}
	ready := h.ids(stateReady)
	var left []string
	for _, entry := range entries {
		if name := entry.Name(); name != usedFile && !slices.Contains(ready, strings.TrimSuffix(name, stateReady)) {
			left = append(left, name)
		}
	}
	return left
}

// logged reports a record of LEVEL and OPERATION whose message holds TEXT.
func (h *harness) logged(level, operation, text string) (dlog.Record, bool) {
	for _, r := range h.logs.Records() {
		if r.Level == level && r.Operation == operation && strings.Contains(r.Message, text) {
			return r, true
		}
	}
	return dlog.Record{}, false
}

// requireCount fails unless EVENT was counted WANT times.
func (h *harness) requireCount(event Event, want int) {
	h.t.Helper()
	h.metrics.mu.Lock()
	defer h.metrics.mu.Unlock()
	if got := h.metrics.counts[event]; got != want {
		h.t.Fatalf("%s counted %d times, want %d (all: %v)", event, got, want, h.metrics.counts)
	}
}

// exists reports whether something stands at PATH.
func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}
