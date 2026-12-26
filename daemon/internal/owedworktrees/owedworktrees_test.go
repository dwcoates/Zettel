package owedworktrees

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/readyworktrees"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/clock/clocktest"
)

// fakeDB holds the leads and records each settle.
type fakeDB struct {
	mu        sync.Mutex
	rows      map[ids.WorkspaceID]workspacestate.Workspace
	repos     []workspacestate.Repository
	owedErr   error
	reposErr  error
	settleErr error
	readErr   error
	settled   map[ids.WorkspaceID]string
}

func (d *fakeDB) OwedWorktrees(context.Context) ([]workspacestate.Workspace, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.owedErr != nil {
		return nil, d.owedErr
	}
	var out []workspacestate.Workspace
	for _, ws := range d.rows {
		if ws.WorktreeOwed() && ws.WorktreeOwedFailure == "" {
			out = append(out, ws)
		}
	}
	return out, nil
}

func (d *fakeDB) SettleOwedWorktree(_ context.Context, id ids.WorkspaceID, failure string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.settleErr != nil {
		return d.settleErr
	}
	ws := d.rows[id]
	if failure == "" {
		ws.WorktreeOwedAt = nil
	}
	ws.WorktreeOwedFailure = failure
	d.rows[id] = ws
	d.settled[id] = failure
	return nil
}

func (d *fakeDB) Workspace(_ context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.readErr != nil {
		return workspacestate.Workspace{}, d.readErr
	}
	return d.rows[id], nil
}

func (d *fakeDB) ListRepositories(context.Context) ([]workspacestate.Repository, error) {
	if d.reposErr != nil {
		return nil, d.reposErr
	}
	return d.repos, nil
}

// fakeGit answers each worktree add through answer, recording its call. Its
// branch stands when standing is set (the leftover of an interrupted cut),
// until a nuke removes it; existsErr and nukeErr fail the probe and the nuke.
type fakeGit struct {
	mu        sync.Mutex
	calls     chan string
	nukes     chan string
	answer    func(ctx context.Context) error
	standing  bool
	existsErr error
	nukeErr   error
	// settled are the directories Settle was asked for, each with whether the
	// branch still stood; settleErr fails it.
	settled   []string
	settleErr error
}

// Create is the worktree maker's half: every worktree is a ready one, taken.
func (g *fakeGit) Create(ctx context.Context, repoDir, branch, baseRef, worktreeDir string) (readyworktrees.Origin, error) {
	g.calls <- strings.Join([]string{repoDir, branch, baseRef, worktreeDir}, " ")
	return readyworktrees.Taken, g.answer(ctx)
}

func (g *fakeGit) Settle(_ context.Context, repoDir, worktreeDir string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settled = append(g.settled, fmt.Sprintf("%s %s standing=%v", repoDir, worktreeDir, g.standing))
	return g.settleErr
}

func (g *fakeGit) BranchExists(_ context.Context, _, _ string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.existsErr != nil {
		return false, g.existsErr
	}
	return g.standing, nil
}

func (g *fakeGit) Nuke(_ context.Context, repoDir, worktreeDir, branch string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nukes <- strings.Join([]string{repoDir, worktreeDir, branch}, " ")
	if g.nukeErr != nil {
		return g.nukeErr
	}
	g.standing = false
	return nil
}

const lead = ids.WorkspaceID("ws-lead")

// harness is a service over one lead owing its worktree in repository
// /src/repo, begun at once.
type harness struct {
	s    *Service
	db   *fakeDB
	git  *fakeGit
	logs *dlog.TestSurfaces
	// clock is the service's clock, which stands until a test moves it.
	clock *clocktest.Fake
	// made is each lead whose views were brought up, madeErr what that answers,
	// and latchOpen whether a watched latch was open by then.
	made      []ids.WorkspaceID
	madeErr   error
	watched   chan struct{}
	latchOpen bool
	// onMade, when set, runs as a lead's views are brought up.
	onMade func(ctx context.Context)
}

// bringUp is the harness's Deps.Made.
func (h *harness) bringUp(ctx context.Context, id ids.WorkspaceID) error {
	h.made = append(h.made, id)
	if h.onMade != nil {
		h.onMade(ctx)
	}
	select {
	case <-h.watched:
		h.latchOpen = true
	default:
	}
	return h.madeErr
}

// bound is the bound the harness gives a git step and a start's wait: the
// clock is the test's, so its length costs nothing.
const bound = time.Minute

func newHarness(t *testing.T, answer func(ctx context.Context) error) *harness {
	t.Helper()
	owed := time.Unix(5, 0)
	h := &harness{
		db: &fakeDB{
			rows: map[ids.WorkspaceID]workspacestate.Workspace{lead: {ID: lead, Name: "Sidebar", Leads: workspacestate.SpaceSubsection, Repo: "repo-1",
				Dir: "/src/repo-worktrees/space-sidebar-wslead", Branch: "space-sidebar-wslead", ParentBranch: "master", WorktreeOwedAt: &owed}},
			repos:   []workspacestate.Repository{{ID: "repo-1", Dir: "/src/repo"}},
			settled: map[ids.WorkspaceID]string{},
		},
		git:   &fakeGit{calls: make(chan string, 4), nukes: make(chan string, 4), answer: answer},
		logs:  dlog.NewTestSurfaces(),
		clock: clocktest.NewFake(t, time.Unix(100, 0)),
	}
	s, err := New(Deps{DB: h.db, Git: h.git, Worktrees: h.git, Begin: func() <-chan struct{} { return begun }, Made: h.bringUp, Bound: bound, Log: h.logs})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s.clock = h.clock
	h.s = s
	return h
}

// begun is a begin latch already closed.
var begun = func() <-chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

func succeed(context.Context) error { return nil }

func TestNewRefusesAMissingCollaborator(t *testing.T) {
	full := func() Deps {
		return Deps{DB: &fakeDB{}, Git: &fakeGit{}, Worktrees: &fakeGit{}, Begin: func() <-chan struct{} { return begun }, Made: func(context.Context, ids.WorkspaceID) error { return nil }, Bound: time.Second, Log: dlog.NewTestSurfaces()}
	}
	tests := []struct {
		name  string
		strip func(*Deps)
	}{
		{name: "no store", strip: func(d *Deps) { d.DB = nil }},
		{name: "no git", strip: func(d *Deps) { d.Git = nil }},
		{name: "no worktree maker", strip: func(d *Deps) { d.Worktrees = nil }},
		{name: "no log", strip: func(d *Deps) { d.Log = nil }},
		{name: "no begin latch", strip: func(d *Deps) { d.Begin = nil }},
		{name: "no made hook", strip: func(d *Deps) { d.Made = nil }},
		{name: "no bound", strip: func(d *Deps) { d.Bound = 0 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			deps := full()
			tt.strip(&deps)

			// Act
			_, err := New(deps)

			// Assert
			if err == nil {
				t.Fatal("New answered no error")
			}
		})
	}
}

func TestAnInterruptedTakeIsEndedBeforeItsBranchIsRemoved(t *testing.T) {
	// Arrange: the take of an earlier daemon left its branch, which its tree
	// still holds checked out.
	h := newHarness(t, succeed)
	h.git.standing = true

	// Act
	h.s.makeAll(context.Background())

	// Assert
	want := "/src/repo /src/repo-worktrees/space-sidebar-wslead standing=true"
	if !slices.Equal(h.git.settled, []string{want}) || h.db.settled[lead] != "" {
		t.Fatalf("settled takes = %v, the debt = %q; want %q first and the worktree made", h.git.settled, h.db.settled[lead], want)
	}
	record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: op, Message: "made the worktree a space's lead owed"})
	if !ok || record.Context["origin"] != string(readyworktrees.Taken) {
		t.Fatalf("record = %+v, want it to say the worktree was taken", record)
	}
}

func TestAnInterruptedTakeThatCannotBeEndedFailsTheLead(t *testing.T) {
	// Arrange
	h := newHarness(t, succeed)
	h.git.settleErr = errors.New("git exploded")

	// Act
	h.s.makeAll(context.Background())

	// Assert
	if failure := h.db.settled[lead]; !strings.Contains(failure, "git exploded") || len(h.git.calls) != 0 {
		t.Fatalf("settled = %q after %d cuts, want the failure and no cut", failure, len(h.git.calls))
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: op}); !ok {
		t.Fatal("the failure was not recorded at ERROR")
	}
}

func TestMakeAllMakesEachOwedWorktreeAndSettlesIt(t *testing.T) {
	// Arrange
	h := newHarness(t, succeed)

	// Act
	h.s.makeAll(context.Background())

	// Assert
	if call := <-h.git.calls; call != "/src/repo space-sidebar-wslead master /src/repo-worktrees/space-sidebar-wslead" {
		t.Fatalf("git call = %q, want the lead's branch cut from its base at its planned directory", call)
	}
	if failure, ok := h.db.settled[lead]; !ok || failure != "" {
		t.Fatalf("settled = %q (%v), want made", failure, ok)
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: op, Message: "made the worktree a space's lead owed"}); !ok {
		t.Fatalf("records = %+v, want the made worktree recorded", h.logs.Records())
	}
}

// TestMakeAllBringsUpAMadeLeadsViewsBeforeItsLatchOpens covers a made worktree,
// whose bring-up may fail without holding a session start, and one that could
// not be made, which has no directory to bring views up in.
func TestMakeAllBringsUpAMadeLeadsViewsBeforeItsLatchOpens(t *testing.T) {
	tests := []struct {
		name    string
		gitErr  error
		madeErr error
		want    []ids.WorkspaceID
	}{
		{name: "made", want: []ids.WorkspaceID{lead}},
		{name: "made, and its views could not be brought up", madeErr: errors.New("database is locked"), want: []ids.WorkspaceID{lead}},
		{name: "not made", gitErr: errors.New("git refused")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, func(context.Context) error { return tt.gitErr })
			h.madeErr = tt.madeErr
			h.watched = h.s.latch(lead)

			// Act
			h.s.makeAll(context.Background())

			// Assert
			if !slices.Equal(h.made, tt.want) || h.latchOpen {
				t.Fatalf("brought up %v with the latch open %v, want %v before it opens", h.made, h.latchOpen, tt.want)
			}
			select {
			case <-h.watched:
			default:
				t.Fatal("the latch stayed shut")
			}
		})
	}
}

// TestADaemonsEndDoesNotCutAMadeLeadsBringUp covers the daemon ending while a
// made lead's views are brought up: the bring-up goes on, under a bound.
func TestADaemonsEndDoesNotCutAMadeLeadsBringUp(t *testing.T) {
	// Arrange
	h := newHarness(t, succeed)
	ctx, end := context.WithCancel(context.Background())
	defer end()
	var cut, overran error
	h.onMade = func(bringUp context.Context) {
		end()
		cut = bringUp.Err()
		h.clock.Advance(bound)
		<-bringUp.Done()
		overran = bringUp.Err()
	}

	// Act
	h.s.makeAll(ctx)

	// Assert
	if len(h.made) != 1 || cut != nil || !errors.Is(overran, context.DeadlineExceeded) {
		t.Fatalf("brought up %v, cut by %v, ended at its bound by %v; want one bring-up, ended by its bound alone", h.made, cut, overran)
	}
}

func TestMakeAllRecordsAWorktreeThatCouldNotBeMade(t *testing.T) {
	tests := []struct {
		name   string
		answer func(ctx context.Context) error
		// hangs is a git step that ends only at its bound, which passes while
		// the step runs.
		hangs       bool
		repos       []workspacestate.Repository
		wantFailure string
		wantBound   bool
	}{
		{name: "git refuses", answer: func(context.Context) error { return errors.New("a branch named space-sidebar-wslead already exists") },
			wantFailure: "already exists"},
		{name: "git runs past its bound", hangs: true,
			wantFailure: "git ran past 1m0s", wantBound: true},
		{name: "its repository is not registered", answer: succeed, repos: []workspacestate.Repository{},
			wantFailure: "is not registered"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, tt.answer)
			if tt.repos != nil {
				h.db.repos = tt.repos
			}
			if tt.hangs {
				h.git.answer = func(ctx context.Context) error {
					h.clock.Advance(bound)
					<-ctx.Done()
					return ctx.Err()
				}
			}
			latch := h.s.latch(lead)

			// Act
			h.s.makeAll(context.Background())

			// Assert
			if failure := h.db.settled[lead]; !strings.Contains(failure, tt.wantFailure) {
				t.Fatalf("settled failure = %q, want it to say %q", failure, tt.wantFailure)
			}
			record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: op,
				Message: "could not make the worktree a space's lead owes; the lead is failed and is not tried again unasked"})
			if !ok || record.Context[dlog.KeyWorkspaceID] != string(lead) || record.Context["space"] != "Sidebar" || record.Context["kind"] != "subsection" {
				t.Fatalf("records = %+v, want the failure recorded with the lead, its space and its kind", h.logs.Records())
			}
			if _, named := record.Context["bound_ms"]; named != tt.wantBound {
				t.Fatalf("record names its bound %v, want %v", named, tt.wantBound)
			}
			select {
			case <-latch:
			default:
				t.Fatal("the failed lead's latch was not opened")
			}
		})
	}
}

// AN INTERRUPTED CUT IS RESUMED: `git worktree add -b` makes the branch before
// the tree, so a daemon cut short between the two leaves the branch standing.
func TestMakeAllResumesAnInterruptedCutByRemovingItsLeftoversFirst(t *testing.T) {
	// Arrange: the branch an earlier daemon's cut left stands.
	h := newHarness(t, succeed)
	h.git.standing = true

	// Act
	h.s.makeAll(context.Background())

	// Assert: the leftovers went, then the worktree was made from its base and settled made.
	if nuke := <-h.git.nukes; nuke != "/src/repo /src/repo-worktrees/space-sidebar-wslead space-sidebar-wslead" {
		t.Fatalf("nuke = %q, want the lead's directory and branch removed in its repository", nuke)
	}
	if call := <-h.git.calls; call != "/src/repo space-sidebar-wslead master /src/repo-worktrees/space-sidebar-wslead" {
		t.Fatalf("git call = %q, want the lead's branch cut again from its base", call)
	}
	if failure, ok := h.db.settled[lead]; !ok || failure != "" {
		t.Fatalf("settled = %q (%v), want made", failure, ok)
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: op,
		Message: "a lead's branch stands while its worktree is still owed: an earlier daemon's cut was interrupted, so its leftovers go and the worktree is made again"}); !ok {
		t.Fatalf("records = %+v, want the resumed cut recorded", h.logs.Records())
	}
}

func TestMakeAllMakesACutWhoseBranchIsAbsentWithoutRemovingAnything(t *testing.T) {
	// Arrange
	h := newHarness(t, succeed)

	// Act
	h.s.makeAll(context.Background())

	// Assert
	<-h.git.calls
	select {
	case nuke := <-h.git.nukes:
		t.Fatalf("nuke = %q, want none for a branch that never stood", nuke)
	default:
	}
}

func TestMakeAllRecordsAResumeThatFails(t *testing.T) {
	tests := []struct {
		name        string
		arrange     func(g *fakeGit)
		wantFailure string
	}{
		{name: "the branch probe fails", arrange: func(g *fakeGit) { g.existsErr = errors.New("git: show-ref exited 128") },
			wantFailure: "tell whether the lead's branch stands: git: show-ref exited 128"},
		{name: "the leftovers cannot be removed", arrange: func(g *fakeGit) { g.standing = true; g.nukeErr = errors.New("git: worktree remove exited 128") },
			wantFailure: "remove the leftovers of the interrupted cut: git: worktree remove exited 128"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, succeed)
			tt.arrange(h.git)

			// Act
			h.s.makeAll(context.Background())

			// Assert: nothing was cut, and the lead is failed with the cause.
			select {
			case call := <-h.git.calls:
				t.Fatalf("git call = %q, want no cut after a failed resume", call)
			default:
			}
			if failure := h.db.settled[lead]; !strings.Contains(failure, tt.wantFailure) {
				t.Fatalf("settled failure = %q, want it to say %q", failure, tt.wantFailure)
			}
			if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: op,
				Message: "could not make the worktree a space's lead owes; the lead is failed and is not tried again unasked"}); !ok {
				t.Fatalf("records = %+v, want the failure recorded", h.logs.Records())
			}
		})
	}
}

func TestMakeAllTriesAFailedLeadNoMore(t *testing.T) {
	// Arrange
	h := newHarness(t, func(context.Context) error { return errors.New("refused") })
	h.s.makeAll(context.Background())
	<-h.git.calls

	// Act
	h.s.makeAll(context.Background())

	// Assert
	select {
	case call := <-h.git.calls:
		t.Fatalf("git was asked again (%q) for a failed lead", call)
	default:
	}
}

func TestMakeAllRecordsAStoreThatFails(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *harness)
		message string
	}{
		{name: "the owed worktrees cannot be read", arrange: func(h *harness) { h.db.owedErr = errors.New("database is locked") },
			message: "could not read the worktrees the spaces' leads owe; none is made until the next wake"},
		{name: "the repositories cannot be read", arrange: func(h *harness) { h.db.reposErr = errors.New("database is locked") },
			message: "could not read the repositories to make the worktrees the spaces' leads owe; none is made until the next wake"},
		{name: "the settle cannot be written", arrange: func(h *harness) { h.db.settleErr = errors.New("database is locked") },
			message: "could not record how making a lead's worktree ended; the debt stands"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, succeed)
			tt.arrange(h)
			latch := h.s.latch(lead)

			// Act
			h.s.makeAll(context.Background())

			// Assert
			if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: op, Message: tt.message}); !ok {
				t.Fatalf("records = %+v, want %q", h.logs.Records(), tt.message)
			}
			select {
			case <-latch:
				t.Fatal("a lead with no settle written had its latch opened")
			default:
			}
		})
	}
}

func TestADaemonStandingDownDuringAReadIsNoFailure(t *testing.T) {
	tests := []struct {
		name     string
		cut      func(d *fakeDB)
		wantStep string
	}{
		{name: "the owed worktrees' read", cut: func(d *fakeDB) { d.owedErr = context.Canceled },
			wantStep: "reading the worktrees the spaces' leads owe"},
		{name: "the repositories' read", cut: func(d *fakeDB) { d.reposErr = context.Canceled },
			wantStep: "reading the repositories of the worktrees the spaces' leads owe"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the store's read is cut short by the daemon's own end.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			h := newHarness(t, succeed)
			tt.cut(h.db)

			// Act
			h.s.makeAll(ctx)

			// Assert
			if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: op}); ok {
				t.Fatalf("records = %+v, want no error for a read the stand-down cut short", h.logs.Records())
			}
			record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: op,
				Message: "the daemon stood down while a read for the worktrees the spaces' leads owe was under way; the next daemon makes them"})
			if !ok || record.Context["step"] != tt.wantStep {
				t.Fatalf("records = %+v, want the stand-down recorded at step %q", h.logs.Records(), tt.wantStep)
			}
		})
	}
}

func TestADaemonStandingDownDuringTheSettleIsNoFailure(t *testing.T) {
	// Arrange: git succeeds, then the daemon's end cuts the settle short.
	ctx, cancel := context.WithCancel(context.Background())
	h := newHarness(t, func(context.Context) error { cancel(); return nil })
	h.db.settleErr = context.Canceled

	// Act
	h.s.makeAll(ctx)

	// Assert
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: op}); ok {
		t.Fatalf("records = %+v, want no error for a settle the stand-down cut short", h.logs.Records())
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: op,
		Message: "the daemon stood down before a lead's worktree was settled; the next daemon settles it"}); !ok {
		t.Fatalf("records = %+v, want the stand-down recorded", h.logs.Records())
	}
}

func TestADaemonStandingDownLeavesTheDebtForTheNext(t *testing.T) {
	// Arrange: git is cut short by the daemon's own end.
	ctx, cancel := context.WithCancel(context.Background())
	h := newHarness(t, func(ctx context.Context) error { cancel(); <-ctx.Done(); return ctx.Err() })

	// Act
	h.s.makeAll(ctx)

	// Assert
	if _, settled := h.db.settled[lead]; settled {
		t.Fatal("a step the stand-down cut short was settled")
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: op,
		Message: "the daemon stood down while a lead's worktree was being made; the next daemon makes it"}); !ok {
		t.Fatalf("records = %+v, want the stand-down recorded", h.logs.Records())
	}
}

func TestRunMakesNothingBeforeThisDaemonIsTheLast(t *testing.T) {
	// Arrange
	h := newHarness(t, succeed)
	gate := make(chan struct{})
	h.s.deps.Begin = func() <-chan struct{} { return gate }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.s.Run(ctx) }()

	// Act: no git step runs until the latch closes; then one does.
	close(gate)
	call := <-h.git.calls
	cancel()

	// Assert
	if !strings.Contains(call, "space-sidebar-wslead") {
		t.Fatalf("git call = %q, want the lead's", call)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want its context's end", err)
	}
}

func TestWakeNeverBlocks(t *testing.T) {
	// Arrange
	h := newHarness(t, succeed)

	// Act: two wakes with no loop to take them.
	h.s.Wake()
	h.s.Wake()

	// Assert: one wake stands.
	if len(h.s.wake) != 1 {
		t.Fatalf("standing wakes = %d, want 1", len(h.s.wake))
	}
}

func TestAwait(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *harness)
		// settle, when set, runs once the wait stands.
		settle  func(h *harness)
		wantErr error
	}{
		{name: "a workspace owing nothing answers at once", arrange: func(h *harness) {
			ws := h.db.rows[lead]
			ws.WorktreeOwedAt = nil
			h.db.rows[lead] = ws
		}},
		{name: "a worktree made while waiting answers once it is", settle: func(h *harness) { h.s.makeAll(context.Background()) }},
		{name: "a failed worktree answers ErrFailed", arrange: func(h *harness) {
			ws := h.db.rows[lead]
			ws.WorktreeOwedFailure = "refused"
			h.db.rows[lead] = ws
		}, wantErr: ErrFailed},
		{name: "a wait past its bound answers ErrWaitOverran", settle: func(h *harness) { h.clock.AwaitArmed(bound); h.clock.Advance(bound) },
			wantErr: ErrWaitOverran},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, succeed)
			if tt.arrange != nil {
				tt.arrange(h)
			}
			answered := make(chan error, 1)

			// Act
			go func() { answered <- h.s.Await(context.Background(), lead) }()
			if tt.settle != nil {
				<-h.s.wake // the wait stands: it woke the maker
				tt.settle(h)
			}
			err := <-answered

			// Assert
			if !errors.Is(err, tt.wantErr) || (tt.wantErr == nil && err != nil) {
				t.Fatalf("Await = %v, want %v", err, tt.wantErr)
			}
			if errors.Is(tt.wantErr, ErrWaitOverran) {
				if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: op,
					Message: "a session start's wait for its lead's worktree ran past its bound"}); !ok {
					t.Fatalf("records = %+v, want the overrun recorded", h.logs.Records())
				}
			}
		})
	}
}

func TestAwaitAnswersAFailedRead(t *testing.T) {
	// Arrange
	h := newHarness(t, succeed)
	h.db.readErr = errors.New("database is locked")

	// Act
	err := h.s.Await(context.Background(), lead)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("Await = %v, want the read's failure", err)
	}
}

func TestMakeAllTakesALeadForgottenWithItsRepositoryAsNoFailure(t *testing.T) {
	// Arrange
	h := newHarness(t, succeed)
	h.db.settleErr = fmt.Errorf("wsm: workspace %s owing its worktree: %w", lead, state.ErrNotFound)
	latch := h.s.latch(lead)

	// Act
	h.s.makeAll(context.Background())

	// Assert
	const message = "a lead was forgotten with its repository while its worktree was being made; nothing is owed"
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: op, Message: message}); !ok {
		t.Fatalf("records = %+v, want %q at INFO", h.logs.Records(), message)
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: op}); ok {
		t.Fatalf("records = %+v, want no ERROR for a forgotten lead", h.logs.Records())
	}
	select {
	case <-latch:
	default:
		t.Fatal("the latch of a forgotten lead stayed shut, so a session start awaiting it would wait out its bound")
	}
}
