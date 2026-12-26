package dlog

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"zettel/logging"
)

// gatedOpens has S's sink opens for the workspace directory DIR wait at the
// gate: entered is closed once the first one stands there, holding its turns,
// and they all go on once release is called.
func gatedOpens(s *surfaces, dir string) (entered <-chan struct{}, release func()) {
	arrived, gate := make(chan struct{}), make(chan struct{})
	var once sync.Once
	real := s.openSink
	s.openSink = func(logsDir, workspaceDir, workspaceID, name, target string, linked bool) (*sink, error) {
		if workspaceDir == dir {
			once.Do(func() { close(arrived) })
			<-gate
		}
		return real(logsDir, workspaceDir, workspaceID, name, target, linked)
	}
	return arrived, func() { close(gate) }
}

// turnsTaken has S tell every name a caller is about to wait for.
func turnsTaken(s *surfaces) <-chan string {
	names := make(chan string, 64)
	s.onTurn = func(name string) { names <- name }
	return names
}

// awaitTurn waits until a caller is about to wait for one of WANTED.
func awaitTurn(names <-chan string, wanted ...string) {
	for !slices.Contains(wanted, <-names) {
	}
}

// during runs ACT while an open of DIR's daemon sink is under way: the open
// stands on the disk, holding both its turns, until ACT is about to wait for one
// of them. It answers once both have returned, with the sink the open answered.
func during(t *testing.T, s *surfaces, dir string, act func() error) (*sink, error) {
	t.Helper()
	id, err := s.mintedID(dir)
	if err != nil {
		t.Fatalf("mintedID: %v", err)
	}
	entered, release := gatedOpens(s, dir)
	turns := turnsTaken(s)
	var opened *sink
	var openErr, actErr error
	var both sync.WaitGroup
	both.Add(2)
	go func() {
		defer both.Done()
		_, opened, openErr = s.resolve(dir, "daemon")
	}()
	<-entered
	// THE OPEN'S OWN TWO TURNS are told before it stands on the disk.
	awaitTurn(turns, dir)
	awaitTurn(turns, id)
	go func() {
		defer both.Done()
		actErr = act()
	}()
	awaitTurn(turns, dir, id)
	release()
	both.Wait()
	if actErr != nil {
		t.Fatalf("the call made during the open: %v", actErr)
	}
	return opened, openErr
}

// entryOf is the entry the surfaces hold for the sink key DIR, or nil.
func entryOf(s *surfaces, dir string) *workspaceSinks {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workspaces[dir]
}

// targetsIn lists the daemon targets under the logs directory, twins apart.
func targetsIn(t *testing.T, s *surfaces) []string {
	t.Helper()
	all, err := filepath.Glob(filepath.Join(s.logsDir, "zettel-*-daemon-*.log"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	var out []string
	for _, path := range all {
		if !strings.HasSuffix(path, ".warn.log") {
			out = append(out, path)
		}
	}
	return out
}

// TestNoSlowCallRunsUnderTheSharedLock: every call that reads the disk or the
// state database fails the test when mu, which every workspace's records take,
// is held around it.
func TestNoSlowCallRunsUnderTheSharedLock(t *testing.T) {
	tests := []struct {
		name string
		// arrange runs before the probes are installed.
		arrange func(t *testing.T, s *surfaces, dir string)
		act     func(s *surfaces, dir string) error
		// calls are the slow calls the act must reach.
		calls []string
	}{
		{
			name:  "a first record opens its sink",
			act:   func(s *surfaces, dir string) error { _, err := s.Workspace(dir); return err },
			calls: []string{"canonical", "stat", "lookup", "open"},
		},
		{
			name: "a second sink of an open workspace",
			arrange: func(t *testing.T, s *surfaces, dir string) {
				if _, err := s.Workspace(dir); err != nil {
					t.Fatalf("Workspace: %v", err)
				}
			},
			act:   func(s *surfaces, dir string) error { return s.ClientLog(dir, sidecarRecord()) },
			calls: []string{"stat", "open"},
		},
		{
			name: "a client's record about a directory that is gone",
			arrange: func(t *testing.T, _ *surfaces, dir string) {
				if err := os.RemoveAll(dir); err != nil {
					t.Fatalf("remove: %v", err)
				}
			},
			act:   func(s *surfaces, dir string) error { return s.ClientLog(dir, sidecarRecord()) },
			calls: []string{"canonical", "stat", "lookup"},
		},
		{
			name:  "an eviction of a directory never logged for",
			act:   func(s *surfaces, dir string) error { return s.Evict(dir) },
			calls: []string{"canonical"},
		},
		{
			name:  "a detach of a directory never logged for",
			act:   func(s *surfaces, dir string) error { return s.DetachDir(dir) },
			calls: []string{"canonical"},
		},
		{
			name:  "an attach of a directory never logged for",
			act:   func(s *surfaces, dir string) error { return s.AttachDir(dir) },
			calls: []string{"canonical"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			s, _ := testSurfaces(t)
			dir := sinkKey(t, t.TempDir())
			if tt.arrange != nil {
				tt.arrange(t, s, dir)
			}
			reached := map[string]bool{}
			probe := func(call string) {
				reached[call] = true
				if !s.mu.TryLock() {
					t.Errorf("%s ran with the shared lock held", call)
					return
				}
				s.mu.Unlock()
			}
			canonical, stat, open := s.canonical, s.stat, s.openSink
			s.canonical = func(path string) (string, error) { probe("canonical"); return canonical(path) }
			s.stat = func(path string) (fs.FileInfo, error) { probe("stat"); return stat(path) }
			s.openSink = func(logsDir, workspaceDir, workspaceID, name, target string, linked bool) (*sink, error) {
				probe("open")
				return open(logsDir, workspaceDir, workspaceID, name, target, linked)
			}
			s.BindWorkspaceIDs(func(path string) (string, error) { probe("lookup"); return mintedTestID(path), nil })

			// Act.
			err := tt.act(s, dir)

			// Assert.
			if err != nil {
				t.Fatalf("the act: %v", err)
			}
			for _, call := range tt.calls {
				if !reached[call] {
					t.Errorf("%s was never reached, so nothing was shown about it", call)
				}
			}
		})
	}
}

func TestAnotherWorkspacesRecordNeverWaitsForAnOpen(t *testing.T) {
	// Arrange: one workspace's open stands on the disk.
	s, _ := testSurfaces(t)
	slow, other := sinkKey(t, t.TempDir()), sinkKey(t, t.TempDir())
	entered, release := gatedOpens(s, slow)
	done := make(chan error, 1)
	go func() {
		_, _, err := s.resolve(slow, "daemon")
		done <- err
	}()
	<-entered

	// Act: another workspace opens its own and writes, with the first unmoved.
	log, err := s.Workspace(other)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	log.Info("daemon.workspace.opened", "opened", nil)

	// Assert.
	if !hasOperation(workspaceRecords(t, other, "daemon"), "daemon.workspace.opened") {
		t.Error("the other workspace's record did not land while the first workspace's open stood")
	}
	release()
	if err := <-done; err != nil {
		t.Fatalf("the open that stood: %v", err)
	}
}

func TestCallersOfOneDirectoryShareOneOpen(t *testing.T) {
	// Arrange.
	const callers = 8
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	var lookups, opens atomic.Int32
	s.BindWorkspaceIDs(func(path string) (string, error) { lookups.Add(1); return mintedTestID(path), nil })
	real := s.openSink
	s.openSink = func(logsDir, workspaceDir, workspaceID, name, target string, linked bool) (*sink, error) {
		opens.Add(1)
		return real(logsDir, workspaceDir, workspaceID, name, target, linked)
	}
	start := make(chan struct{})
	sinks, errs := make([]*sink, callers), make([]error, callers)
	var all sync.WaitGroup
	for i := range callers {
		all.Add(1)
		go func() {
			defer all.Done()
			<-start
			_, sinks[i], errs[i] = s.resolve(dir, "daemon")
		}()
	}

	// Act.
	close(start)
	all.Wait()

	// Assert.
	for i := range callers {
		if errs[i] != nil || sinks[i] == nil || sinks[i] != sinks[0] {
			t.Fatalf("caller %d got sink %p, %v; want the first caller's %p", i, sinks[i], errs[i], sinks[0])
		}
	}
	if got := opens.Load(); got != 2 {
		t.Errorf("opened %d files, want the sink and its twin", got)
	}
	if got := lookups.Load(); got != 1 {
		t.Errorf("looked the id up %d times, want once", got)
	}
}

func TestTwoDirectoriesOfOneWorkspaceShareOneTarget(t *testing.T) {
	// Arrange.
	s, _ := testSurfaces(t)
	first, second := sinkKey(t, t.TempDir()), sinkKey(t, t.TempDir())
	s.BindWorkspaceIDs(func(string) (string, error) { return mintedTestID("/one"), nil })

	// Act: the second directory is met while the first one's open stands.
	_, err := during(t, s, first, func() error { _, _, err := s.resolve(second, "daemon"); return err })

	// Assert.
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got := targetsIn(t, s); len(got) != 1 {
		t.Fatalf("targets = %v, want one for the one workspace", got)
	}
}

func TestAnEvictionDuringAnOpenClosesWhatItOpened(t *testing.T) {
	// Arrange.
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())

	// Act.
	opened, err := during(t, s, dir, func() error { return s.Evict(dir) })

	// Assert.
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if entryOf(s, dir) != nil {
		t.Error("the evicted workspace still has an entry")
	}
	if err := opened.write([]byte("late\n")); !errors.Is(err, ErrSinkClosed) {
		t.Errorf("write to the evicted sink = %v, want ErrSinkClosed", err)
	}
	if _, reopened, err := s.resolve(dir, "daemon"); err != nil || reopened.target != opened.target {
		t.Errorf("the next record's sink = %v, %v; want the same target %s", reopened, err, opened.target)
	}
}

func TestADetachDuringAnOpenLeavesNoLinkBehind(t *testing.T) {
	// Arrange.
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())

	// Act.
	opened, err := during(t, s, dir, func() error { return s.DetachDir(dir) })

	// Assert: the removal that follows a detach stays a removal.
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if opened.link != "" {
		t.Errorf("the sink still holds the link %s of a detached directory", opened.link)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := s.ClientLog(dir, sidecarRecord()); err != nil {
		t.Fatalf("ClientLog: %v", err)
	}
	if present(t, dir) {
		t.Error("a record after the detach brought the removed directory back")
	}
}

func TestAnAttachDuringADetachedOpenDropsWhatItOpened(t *testing.T) {
	// Arrange.
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	if err := s.DetachDir(dir); err != nil {
		t.Fatalf("DetachDir: %v", err)
	}

	// Act.
	opened, err := during(t, s, dir, func() error { return s.AttachDir(dir) })

	// Assert: the workspace's next sink is linked into its directory.
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if err := opened.write([]byte("late\n")); !errors.Is(err, ErrSinkClosed) {
		t.Errorf("write to the dropped sink = %v, want ErrSinkClosed", err)
	}
	if _, linked, err := s.resolve(dir, "daemon"); err != nil || linked.link == "" {
		t.Errorf("the next sink = %+v, %v; want one linked into the directory", linked, err)
	}
}

func TestADiscardDuringAnOpenRemovesWhatItOpened(t *testing.T) {
	// Arrange.
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	var report DiscardReport

	// Act.
	opened, err := during(t, s, dir, func() (err error) {
		report, err = s.DiscardWorkspace(dir, mintedTestID(dir), false)
		return err
	})

	// Assert.
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if present(t, opened.target) {
		t.Errorf("the target %s survives the discard", opened.target)
	}
	link := filepath.Join(dir, linkDirRel, "daemon.log")
	want := []string{link, logging.WarningsPath(link)}
	if !slices.Equal(report.Links, want) || present(t, want[0]) || present(t, want[1]) {
		t.Errorf("links removed = %v, want %v, the two naming the removed target and its warnings file", report.Links, want)
	}
}

func TestAnOpenBehindADiscardStartsAfresh(t *testing.T) {
	// Arrange: an open that resolved its workspace waits for the workspace's
	// turn, which a discard holds.
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	id := mintedTestID(dir)
	if _, _, err := s.resolve(dir, "daemon"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	old := entryOf(s, dir)
	end := s.take(&s.idTurns, id)
	turns := turnsTaken(s)
	done := make(chan error, 1)
	go func() {
		_, _, err := s.resolve(dir, "sidecar")
		done <- err
	}()
	awaitTurn(turns, id)

	// Act: the entry and its targets go while the turn is held.
	s.mu.Lock()
	delete(s.workspaces, dir)
	delete(s.targets, id+"/daemon")
	s.mu.Unlock()
	end()

	// Assert.
	if err := <-done; err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if fresh := entryOf(s, dir); fresh == nil || fresh == old || fresh.sinks["sidecar"] == nil {
		t.Errorf("entry = %+v, want a fresh one holding the sidecar sink", fresh)
	}
	if err := closeWorkspace(old); err != nil {
		t.Fatalf("close the dropped entry: %v", err)
	}
}

func TestACloseDuringAnOpenWaitsForItAndKeepsNothingOpen(t *testing.T) {
	// Arrange.
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())

	// Act.
	opened, err := during(t, s, dir, s.Close)

	// Assert: Close waited for the open, which found the surfaces closed.
	if !errors.Is(err, errSurfacesClosed) || opened != nil {
		t.Fatalf("resolve = %v, %v; want the closed refusal", opened, err)
	}
	if entryOf(s, dir) != nil {
		t.Error("an entry survives Close")
	}
}

func TestInstallIntoClosedSurfacesClosesThePair(t *testing.T) {
	// Arrange.
	s, runLog := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	ws := &workspaceSinks{dir: dir, id: mintedTestID(dir), sinks: map[string]*sink{}}
	pair, err := s.openPair(ws, "daemon", "")
	if err != nil {
		t.Fatalf("openPair: %v", err)
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	t.Cleanup(func() {
		s.mu.Lock()
		s.closed = false
		s.mu.Unlock()
	})

	// Act.
	err = s.install(ws, pair)

	// Assert.
	if !errors.Is(err, errSurfacesClosed) {
		t.Fatalf("install = %v, want the closed refusal", err)
	}
	for _, opened := range pair {
		if err := opened.sk.write([]byte("late\n")); !errors.Is(err, ErrSinkClosed) {
			t.Errorf("write to %s = %v, want ErrSinkClosed", opened.name, err)
		}
	}
	if len(ws.sinks) != 0 || entryOf(s, dir) != nil {
		t.Error("closed surfaces took the sinks")
	}
	if hasOperation(readRecords(t, runLog), "daemon.dlog.sink_opened") {
		t.Error("an open that installed nothing was reported")
	}
}

func TestAFailedOpenInstallsNothingAndTheNextRecordTriesAgain(t *testing.T) {
	broken := errors.New("the disk is broken")
	tests := []struct {
		name string
		// fail breaks one call of the open, and the answer mends it.
		fail func(s *surfaces) (mend func())
	}{
		{
			name: "the directory cannot be read",
			fail: func(s *surfaces) func() {
				real := s.stat
				s.stat = func(string) (fs.FileInfo, error) { return nil, broken }
				return func() { s.stat = real }
			},
		},
		{
			name: "the lookup fails",
			fail: func(s *surfaces) func() {
				s.BindWorkspaceIDs(func(string) (string, error) { return "", broken })
				return func() { bindTestWorkspaceIDs(s) }
			},
		},
		{name: "the sink does not open", fail: failingOpen("daemon", broken)},
		{name: "its warnings twin does not open", fail: failingOpen("daemon.warn", broken)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			s, runLog := testSurfaces(t)
			dir := sinkKey(t, t.TempDir())
			mend := tt.fail(s)

			// Act.
			_, _, err := s.resolve(dir, "daemon")

			// Assert.
			if !errors.Is(err, broken) {
				t.Fatalf("resolve = %v, want the failure", err)
			}
			if entryOf(s, dir) != nil {
				t.Error("a failed open left an entry")
			}
			if hasOperation(readRecords(t, runLog), "daemon.dlog.sink_opened") {
				t.Error("a failed open was reported as one")
			}
			mend()
			if _, _, err := s.resolve(dir, "daemon"); err != nil {
				t.Fatalf("the next resolve: %v", err)
			}
			if got := targetsIn(t, s); len(got) != 1 {
				t.Errorf("targets = %v, want one after the retry", got)
			}
		})
	}
}

// failingOpen fails the open of the sink NAME with CAUSE.
func failingOpen(name string, cause error) func(*surfaces) func() {
	return func(s *surfaces) func() {
		real := s.openSink
		s.openSink = func(logsDir, workspaceDir, workspaceID, sinkName, target string, linked bool) (*sink, error) {
			if sinkName == name {
				return nil, cause
			}
			return real(logsDir, workspaceDir, workspaceID, sinkName, target, linked)
		}
		return func() { s.openSink = real }
	}
}

// TestADetachedTwinsFailureKeepsTheTarget: with no link on disk to name it, the
// minted target is remembered, so the retry appends to it and mints no second.
func TestADetachedTwinsFailureKeepsTheTarget(t *testing.T) {
	// Arrange.
	s, _ := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	if err := s.DetachDir(dir); err != nil {
		t.Fatalf("DetachDir: %v", err)
	}
	mend := failingOpen("daemon.warn", errors.New("the disk is broken"))(s)
	if _, _, err := s.resolve(dir, "daemon"); err == nil {
		t.Fatal("resolve succeeded with its twin broken")
	}
	mend()

	// Act.
	_, _, err := s.resolve(dir, "daemon")

	// Assert.
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got := targetsIn(t, s); len(got) != 1 {
		t.Fatalf("targets = %v, want the one minted before the failure", got)
	}
}

// TestALookupThatWritesARecordDoesNotWaitForItsOwnOpen: the bound lookup reads
// the state database, whose client writes to the service logger alone, and the
// service logger takes no turn.
func TestALookupThatWritesARecordDoesNotWaitForItsOwnOpen(t *testing.T) {
	// Arrange.
	s, runLog := testSurfaces(t)
	dir := sinkKey(t, t.TempDir())
	s.BindWorkspaceIDs(func(path string) (string, error) {
		s.Global().Info("daemon.wsm.workspace_by_dir", "the read was slow", nil)
		return mintedTestID(path), nil
	})

	// Act.
	_, err := s.Workspace(dir)

	// Assert.
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	if !hasOperation(readRecords(t, runLog), "daemon.wsm.workspace_by_dir") {
		t.Error("the lookup's own record is missing from the run log")
	}
}

// TestOneSpellingHasOneKey: a second caller that canonicalized the same spelling
// meanwhile installed its answer first, and that answer is everyone's.
func TestOneSpellingHasOneKey(t *testing.T) {
	// Arrange.
	s, _ := testSurfaces(t)
	calls := 0
	s.canonical = func(string) (string, error) {
		calls++
		if calls > 1 {
			return "/volume/First", nil
		}
		if _, err := s.sinkKey("/volume/first"); err != nil {
			t.Fatalf("the caller that came between: %v", err)
		}
		return "/volume/Second", nil
	}

	// Act.
	key, err := s.sinkKey("/volume/first")

	// Assert.
	if err != nil {
		t.Fatalf("sinkKey: %v", err)
	}
	if key != "/volume/First" {
		t.Fatalf("key = %q, want the first one installed", key)
	}
}
