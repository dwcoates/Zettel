package mainsync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/briefprompt/briefprompttest"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/gitclient"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/prompthandler"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/promptroute"
	"zettel/daemon/internal/repodivergence"
	"zettel/daemon/internal/workspace"
	"zettel/logging/clock/clocktest"
)

// GIT IS NEVER CALLED: fakeGit answers from a script and records each
// fast-forward.

const repoID ids.RepoID = "repo-1"

var t0 = time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

type fakeStore struct {
	main workspacestate.Workspace
	// rereads, when set, answers every read of the main workspace after the
	// first.
	rereads func() (workspacestate.Workspace, error)
	reads   int
	told    map[ids.RepoID]mergestate.MainSyncTold
	noWS    bool
}

func (f *fakeStore) ListRepositories(context.Context) ([]workspacestate.Repository, error) {
	return []workspacestate.Repository{{ID: repoID, Dir: "/repos/main"}}, nil
}

func (f *fakeStore) WorkspaceByDir(context.Context, string) (workspacestate.Workspace, error) {
	if f.noWS {
		return workspacestate.Workspace{}, state.ErrNotFound
	}
	if f.reads++; f.reads > 1 && f.rereads != nil {
		return f.rereads()
	}
	return f.main, nil
}

func (f *fakeStore) MainSyncTold(_ context.Context, repo ids.RepoID) (mergestate.MainSyncTold, bool, error) {
	t, ok := f.told[repo]
	return t, ok, nil
}

func (f *fakeStore) RecordMainSyncTold(_ context.Context, repo ids.RepoID, t mergestate.MainSyncTold) error {
	f.told[repo] = t
	return nil
}

type fakeGit struct {
	ffErr error
	ffs   []string
	// during, when set, runs inside each fast-forward.
	during func()
}

func (g *fakeGit) ResolveRef(_ context.Context, _, ref string) (string, error) {
	return "sha-of-" + ref, nil
}

func (g *fakeGit) FastForward(_ context.Context, dir, commit string) error {
	g.ffs = append(g.ffs, dir+" "+commit)
	if g.during != nil {
		g.during()
	}
	return g.ffErr
}

type fakeTarget struct {
	busy           bool
	held, released int
}

func (t *fakeTarget) HoldTargetForSync(context.Context, string) (func(), bool, error) {
	if t.busy {
		return nil, false, nil
	}
	t.held++
	return func() { t.released++ }, true, nil
}

type fakeTurns struct {
	held []string
	// before runs once the hold is asked for and before it is taken; refused,
	// when set, is the hold's answer in place of taking it.
	before  func()
	refused error
}

func (f *fakeTurns) Exclusively(ctx context.Context, ws ids.WorkspaceID, what string, perform func(context.Context) error) error {
	if f.before != nil {
		f.before()
	}
	if f.refused != nil {
		return f.refused
	}
	f.held = append(f.held, string(ws)+" "+what)
	return perform(ctx)
}

type fakePrompts struct {
	got    []string
	origin conversationv1.PromptOrigin
	// refusals answer the submissions in order, one each, before any is
	// accepted; attempts counts every submission, refused or not.
	refusals []error
	attempts int
}

func (p *fakePrompts) Submit(_ context.Context, _ ids.WorkspaceID, said *conversationv1.UserSaid, _ string, origin conversationv1.PromptOrigin, _ *ids.WorkspaceID, _ promptstate.Delivery, _ *feedid.Ref) (prompthandler.Outcome, error) {
	p.attempts++
	if len(p.refusals) > 0 {
		refusal := p.refusals[0]
		p.refusals = p.refusals[1:]
		return prompthandler.Outcome{}, refusal
	}
	p.got = append(p.got, said.GetContent().GetBlocks()[0].GetText().GetText())
	p.origin = origin
	return prompthandler.Outcome{Turn: "turn-1"}, nil
}

type rig struct {
	s       *Syncer
	store   *fakeStore
	git     *fakeGit
	target  *fakeTarget
	turns   *fakeTurns
	prompts *fakePrompts
	log     *dlog.TestLogger
	// mayRun answers whether a turn may run in the workspace at asked.
	mayRun bool
	asked  []string
	// mayRunErr fails every read of whether a turn may run, and openErr every
	// reopening.
	mayRunErr, openErr error
	// handingOver makes the daemon stop serving.
	handingOver bool
	// elsewhere names the other daemon serving the main workspace, empty
	// while this one does.
	elsewhere string
	opened    []ids.WorkspaceID
}

// whoServes is Deps.WhoServes: the faked rollout's answer.
func (r *rig) whoServes(ids.WorkspaceID) (string, bool) {
	if r.elsewhere != "" {
		return r.elsewhere, false
	}
	return "this-daemon", true
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{store: &fakeStore{main: workspacestate.Workspace{ID: "main-ws", Dir: "/repos/main"}, told: map[ids.RepoID]mergestate.MainSyncTold{}},
		git: &fakeGit{}, target: &fakeTarget{}, turns: &fakeTurns{}, prompts: &fakePrompts{}, log: dlog.NewTestLogger()}
	var err error
	r.s, err = New(Deps{Store: r.store, Git: r.git, Target: r.target, Turns: r.turns,
		TurnMayRun: func(ws ids.WorkspaceID, dir string) (bool, error) {
			r.asked = append(r.asked, string(ws)+" "+dir)
			return r.mayRun, r.mayRunErr
		},
		Open:    func(_ context.Context, ws ids.WorkspaceID) error { r.opened = append(r.opened, ws); return r.openErr },
		Notices: &briefprompttest.Meter{},
		Briefs: func(name string, v map[string]string) (string, error) {
			return name + "|" + v["branch"] + "|" + v["upstream_sha"] + "|" + v["cause"], nil
		},
		MintKey: func(p string) (string, error) { return p, nil }, Serves: func() bool { return !r.handingOver }, WhoServes: r.whoServes, Clock: clocktest.NewFake(t, t0), Log: r.log})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func behind(ahead, behind int) repodivergence.Counted {
	return repodivergence.Counted{Branch: "master", Upstream: "origin/master", Fetched: "refs/zettel/origin/master", Ahead: ahead, Behind: behind}
}

func (r *rig) sync(m repodivergence.Counted) { r.s.Sync(context.Background(), r.prompts, repoID, m) }

func TestABranchBehindAndNotAheadIsFastForwardedUnderBothHolds(t *testing.T) {
	// Arrange
	r := newRig(t)

	// Act
	r.sync(behind(0, 3))

	// Assert
	if len(r.git.ffs) != 1 || r.git.ffs[0] != "/repos/main refs/zettel/origin/master" {
		t.Fatalf("fast-forwards = %v, want one to the upstream", r.git.ffs)
	}
	if !slices.Equal(r.asked, []string{"main-ws /repos/main"}) {
		t.Fatalf("whether a turn may run was asked of %q, want of the main workspace and its checkout", r.asked)
	}
	if len(r.turns.held) != 1 || r.turns.held[0] != "main-ws main sync" || r.target.released != 1 {
		t.Fatalf("turns held %v, target released %d; want both holds taken and released", r.turns.held, r.target.released)
	}
	if len(r.prompts.got) != 0 {
		t.Fatalf("told %q, want no workspace involved", r.prompts.got)
	}
	if _, ok := dlog.FindRecord(r.log.Records(), dlog.RecordQuery{Level: "info", Operation: opSync, Message: "fast-forwarded the main checkout to its upstream"}); !ok {
		t.Fatalf("no record of the fast-forward: %+v", r.log.Records())
	}
}

func TestASyncWaitsForTheNextSweep(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(r *rig)
		message string
	}{
		{name: "a merge of the repository is in flight", arrange: func(r *rig) { r.target.busy = true },
			message: "a merge of the repository is in line or running; the sync waits for the next sweep"},
		{name: "a turn may run in the main workspace", arrange: func(r *rig) { r.mayRun = true },
			message: "a turn runs in the main workspace, or may; the sync waits for the next sweep"},
		{name: "this daemon began a handover before the hold was taken", arrange: func(r *rig) { r.turns.before = func() { r.handingOver = true } },
			message: "this daemon began handing its workspaces over; the sync is its successor's"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := newRig(t)
			tt.arrange(r)

			// Act
			r.sync(behind(0, 3))

			// Assert
			if len(r.git.ffs) != 0 || len(r.prompts.got) != 0 {
				t.Fatalf("fast-forwards %v, told %q; want neither", r.git.ffs, r.prompts.got)
			}
			if _, ok := dlog.FindRecord(r.log.Records(), dlog.RecordQuery{Level: "debug", Operation: opSync, Message: tt.message}); !ok {
				t.Fatalf("no record %q: %+v", tt.message, r.log.Records())
			}
		})
	}
}

func TestAClosedMainWorkspaceIsFastForwardedWithoutItsTurnHold(t *testing.T) {
	// Arrange
	r := newRig(t)
	r.store.main.Finished = true

	// Act
	r.sync(behind(0, 1))

	// Assert
	if len(r.git.ffs) != 1 || len(r.turns.held) != 0 {
		t.Fatalf("fast-forwards %v, turns held %v; want the fast-forward with no turn to hold", r.git.ffs, r.turns.held)
	}
}

// putOffMessage is the record of a sync another daemon's serving puts off.
const putOffMessage = "the main workspace is served by another daemon, or moving to one; its checkout waits for the first sweep after this daemon serves it"

// repairPutOffMessage is the record of a repair prompt refused while the main
// workspace moves between daemons.
const repairPutOffMessage = "the main workspace is served by another daemon, or moving to one, and could not be told; a later sweep tells it"

// putOffs answers the daemon each record of a put-off sync names, in order,
// one of a repair prompt marked so.
func (r *rig) putOffs() []string {
	var out []string
	for _, rec := range r.log.Records() {
		named := fmt.Sprint(rec.Level, " ", rec.Context[dlog.KeyWorkspaceID], " ", rec.Context["serving_daemon"])
		switch rec.Message {
		case putOffMessage:
			out = append(out, named)
		case repairPutOffMessage:
			out = append(out, "repair "+named)
		}
	}
	return out
}

func TestASyncOfAWorkspaceServedElsewhereIsPutOff(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(r *rig)
		m       repodivergence.Counted
		want    string
	}{
		{name: "before the hold is asked for", arrange: func(r *rig) { r.elsewhere = "elder" }, m: behind(0, 3), want: "info main-ws elder"},
		{name: "a finished main workspace", arrange: func(r *rig) { r.elsewhere, r.store.main.Finished = "elder", true }, m: behind(0, 3), want: "info main-ws elder"},
		{name: "it left before the hold was taken", arrange: func(r *rig) { r.turns.before = func() { r.elsewhere = "newer" } }, m: behind(0, 3), want: "info main-ws newer"},
		{name: "the hold refuses it as moved away", arrange: func(r *rig) {
			r.turns.refused = fmt.Errorf("promptqueue: main-ws: %w", bounce.ErrMovedAway)
		}, m: behind(0, 3), want: "info main-ws " + movingAway},
		{name: "a finished one that left before the fast-forward", arrange: func(r *rig) {
			r.store.main.Finished = true
			r.store.rereads = func() (workspacestate.Workspace, error) { r.elsewhere = "newer"; return r.store.main, nil }
		}, m: behind(0, 3), want: "info main-ws newer"},
		{name: "the repair prompt is refused as moved away", arrange: func(r *rig) { r.prompts.refusals = []error{bounce.ErrMovedAway} }, m: behind(1, 3), want: "repair info main-ws " + movingAway},
		{name: "no daemon asked takes the repair prompt", arrange: func(r *rig) {
			r.prompts.refusals = []error{fmt.Errorf("submit: %w: not_yet_adopted", promptroute.ErrServedElsewhere)}
		}, m: behind(1, 3), want: "repair info main-ws " + movingAway},
		{name: "the reopening is refused on the serving standing", arrange: func(r *rig) {
			r.store.main.Finished, r.openErr = true, &workspace.Refusal{Arm: workspace.ArmTransferringAway}
		}, m: behind(1, 3), want: "repair info main-ws " + movingAway},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := newRig(t)
			tt.arrange(r)

			// Act
			r.sync(tt.m)

			// Assert
			if len(r.git.ffs) != 0 || len(r.prompts.got) != 0 || len(r.store.told) != 0 {
				t.Fatalf("fast-forwards %v, told %q, recorded %v; want none", r.git.ffs, r.prompts.got, r.store.told)
			}
			if got := r.putOffs(); len(got) != 1 || got[0] != tt.want {
				t.Fatalf("put-off records = %q, want one %q", got, tt.want)
			}
			if rec, ok := dlog.FindRecord(r.log.Records(), dlog.RecordQuery{Level: "error", Operation: opSync}); ok {
				t.Fatalf("a put-off sync recorded an error: %+v", rec)
			}
			if tt.m.Ahead == 0 && r.target.released != r.target.held {
				t.Fatalf("the merge target was held %d times and released %d", r.target.held, r.target.released)
			}
		})
	}
}

func TestADivergedBranchIsToldWhicheverDaemonServesItsWorkspace(t *testing.T) {
	// Arrange
	r := newRig(t)
	r.elsewhere = "elder"

	// Act
	r.sync(behind(1, 3))

	// Assert
	if len(r.prompts.got) != 1 || len(r.git.ffs) != 0 {
		t.Fatalf("told %q, fast-forwards %v; want the one repair prompt and nothing written", r.prompts.got, r.git.ffs)
	}
	if got := r.putOffs(); len(got) != 0 {
		t.Fatalf("put-off records = %q, want none", got)
	}
}

func TestAMainWorkspaceReopenedBeforeTheTargetIsHeldIsSyncedUnderItsTurnHold(t *testing.T) {
	// Arrange
	r := newRig(t)
	r.store.main.Finished = true
	r.store.rereads = func() (workspacestate.Workspace, error) { r.store.main.Finished = false; return r.store.main, nil }

	// Act
	r.sync(behind(0, 1))

	// Assert
	if len(r.git.ffs) != 1 || len(r.turns.held) != 1 {
		t.Fatalf("fast-forwards %v, turns held %v; want the fast-forward under the turn hold", r.git.ffs, r.turns.held)
	}
}

func TestAMainWorkspaceUnreadableUnderTheTargetsHoldIsNotSynced(t *testing.T) {
	// Arrange
	r := newRig(t)
	r.store.rereads = func() (workspacestate.Workspace, error) {
		return workspacestate.Workspace{}, errors.New("disk I/O error")
	}

	// Act
	r.sync(behind(0, 1))

	// Assert
	if len(r.git.ffs) != 0 || r.target.released != 1 {
		t.Fatalf("fast-forwards %v, target released %d; want nothing written and the target released", r.git.ffs, r.target.released)
	}
	if _, ok := dlog.FindRecord(r.log.Records(), dlog.RecordQuery{Level: "error", Operation: opSync, Message: "could not read the main workspace again under the merge target's hold; its checkout is not synced this sweep"}); !ok {
		t.Fatalf("the failed read was not recorded: %+v", r.log.Records())
	}
}

func TestAFailureToHoldOrReadTheMainWorkspaceIsRecordedAndNotTold(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(r *rig, err error)
	}{
		{name: "whether a turn runs could not be read", arrange: func(r *rig, err error) { r.mayRunErr = err }},
		{name: "the turn sequence could not be held", arrange: func(r *rig, err error) { r.turns.refused = err }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := newRig(t)
			tt.arrange(r, errors.New("the store is closed"))

			// Act
			r.sync(behind(0, 3))

			// Assert
			if len(r.git.ffs) != 0 || len(r.prompts.got) != 0 || len(r.store.told) != 0 {
				t.Fatalf("fast-forwards %v, told %q, recorded %v; want none", r.git.ffs, r.prompts.got, r.store.told)
			}
			rec, ok := dlog.FindRecord(r.log.Records(), dlog.RecordQuery{Level: "error", Operation: opSync, Message: "could not hold the main workspace's turns, or read whether one runs; its checkout is not synced this sweep"})
			if !ok || rec.Context[dlog.KeyWorkspaceID] != "main-ws" || !strings.Contains(fmt.Sprint(rec.Context["cause"]), "the store is closed") {
				t.Fatalf("record = %+v, want the failure at ERROR with its workspace and cause", rec)
			}
			if got := r.putOffs(); len(got) != 0 {
				t.Fatalf("put-off records = %q, want none", got)
			}
		})
	}
}

func TestASyncThatFailedToReadIsMadeOnTheNextSweep(t *testing.T) {
	// Arrange
	r := newRig(t)
	r.mayRunErr = errors.New("the lock is unreadable")
	r.sync(behind(0, 3))
	r.mayRunErr = nil

	// Act
	r.sync(behind(0, 3))

	// Assert
	if len(r.git.ffs) != 1 || len(r.prompts.got) != 0 {
		t.Fatalf("fast-forwards %v, told %q; want the one fast-forward", r.git.ffs, r.prompts.got)
	}
}

func TestASyncCutByTheDaemonsStopIsNoError(t *testing.T) {
	tests := []struct {
		name string
		// arrange has the sync end as the daemon's stop, which STOP makes, ends
		// it.
		arrange func(r *rig, stop func())
	}{
		{name: "in the wait for the hold", arrange: func(r *rig, stop func()) {
			r.turns.before = func() { stop(); r.turns.refused = context.Canceled }
		}},
		{name: "in git's fast-forward", arrange: func(r *rig, stop func()) {
			r.git.during, r.git.ffErr = stop, context.Canceled
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := newRig(t)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			tt.arrange(r, stop)

			// Act
			r.s.Sync(ctx, r.prompts, repoID, behind(0, 3))

			// Assert
			if len(r.prompts.got) != 0 || len(r.store.told) != 0 {
				t.Fatalf("told %q, recorded %v; want nobody told", r.prompts.got, r.store.told)
			}
			if rec, ok := dlog.FindRecord(r.log.Records(), dlog.RecordQuery{Level: "error", Operation: opSync}); ok {
				t.Fatalf("a stop recorded an error: %+v", rec)
			}
			if _, ok := dlog.FindRecord(r.log.Records(), dlog.RecordQuery{Level: "debug", Operation: opSync, Message: "the daemon stopped before the main checkout was fast-forwarded; its next start sweeps again"}); !ok {
				t.Fatalf("no record of the cut sync: %+v", r.log.Records())
			}
		})
	}
}

func TestARepairPromptPutOffIsRecordedOnceAndToldOnTheNextSweep(t *testing.T) {
	// Arrange: two sweeps are refused while the workspace moves, the third is
	// taken, and a later failure is refused again.
	r := newRig(t)
	moved := bounce.ErrMovedAway
	r.prompts.refusals = []error{moved, moved}

	// Act
	for range 3 {
		r.sync(behind(1, 3))
	}
	r.prompts.refusals = []error{moved}
	r.sync(laterDivergence())

	// Assert
	if len(r.prompts.got) != 1 {
		t.Fatalf("told %q, want the one repair prompt the third sweep got through", r.prompts.got)
	}
	want := []string{"repair info main-ws " + movingAway, "repair info main-ws " + movingAway}
	if got := r.putOffs(); !slices.Equal(got, want) {
		t.Fatalf("put-off records = %q, want one for each time it began to wait", got)
	}
}

func TestARepairPutOffAgainIsRecordedAgainOnceTheWorkspaceWasReached(t *testing.T) {
	told := behind(1, 3)
	tests := []struct {
		name string
		// between is the sweep between the two put-offs, which finds the
		// workspace where it can be told.
		between func(r *rig)
	}{
		{name: "the failure had been told already", between: func(r *rig) { r.sync(told) }},
		{name: "the workspace stood at its cold gate", between: func(r *rig) {
			r.prompts.refusals = []error{coldGate}
			r.sync(laterDivergence())
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: one failure is told, and the next is put off.
			r := newRig(t)
			r.sync(told)
			r.prompts.refusals = []error{bounce.ErrMovedAway}
			r.sync(laterDivergence())
			tt.between(r)

			// Act
			r.prompts.refusals = []error{bounce.ErrMovedAway}
			r.sync(laterDivergence())

			// Assert
			want := []string{"repair info main-ws " + movingAway, "repair info main-ws " + movingAway}
			if got := r.putOffs(); !slices.Equal(got, want) {
				t.Fatalf("put-off records = %q, want one for each time it began to wait", got)
			}
		})
	}
}

// laterDivergence is a diverged branch whose upstream has moved on since
// behind's.
func laterDivergence() repodivergence.Counted {
	later := behind(1, 3)
	later.Fetched = "refs/zettel/origin/later"
	return later
}

func TestAPutOffSyncRunsOnTheFirstSweepAfterItsWorkspaceArrives(t *testing.T) {
	// Arrange
	r := newRig(t)
	r.elsewhere = "elder"
	r.sync(behind(0, 3))
	r.elsewhere = ""

	// Act
	r.sync(behind(0, 3))

	// Assert
	if len(r.git.ffs) != 1 || len(r.prompts.got) != 0 {
		t.Fatalf("fast-forwards %v, told %q; want the one fast-forward", r.git.ffs, r.prompts.got)
	}
}

func TestAPutOffSyncIsRecordedOncePerChange(t *testing.T) {
	tests := []struct {
		name string
		// sweeps are who serves the main workspace at each sweep, empty for
		// this daemon.
		sweeps []string
		want   []string
	}{
		{name: "the same daemon at every sweep", sweeps: []string{"elder", "elder", "elder"}, want: []string{"info main-ws elder"}},
		{name: "another daemon takes it", sweeps: []string{"elder", "newer", "newer"}, want: []string{"info main-ws elder", "info main-ws newer"}},
		{name: "it was served here in between", sweeps: []string{"elder", "", "elder"}, want: []string{"info main-ws elder", "info main-ws elder"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := newRig(t)

			// Act
			for _, daemon := range tt.sweeps {
				r.elsewhere = daemon
				r.sync(behind(0, 3))
			}

			// Assert
			if got := r.putOffs(); !slices.Equal(got, tt.want) {
				t.Fatalf("put-off records = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAFailedFastForwardIsToldToTheMainWorkspaceOnce(t *testing.T) {
	localChanges := &gitclient.Error{Args: []string{"merge", "--ff-only", "refs/zettel/origin/master"}, ExitCode: 1,
		Stderr: "error: Your local changes to the following files would be overwritten by merge:\n\tconfig.el\n\tlisp/a.el\nPlease commit your changes or stash them before you merge.\nAborting\n"}
	tests := []struct {
		name  string
		m     repodivergence.Counted
		ffErr error
		want  string
	}{
		{name: "a diverged branch", m: behind(2, 3), want: "holds 2 commit(s) the upstream lacks, and lacks 3"},
		{name: "local changes in the way", m: behind(0, 3), ffErr: localChanges, want: "- `config.el`\n- `lisp/a.el`"},
		{name: "git failing otherwise", m: behind(0, 3), ffErr: &gitclient.Error{Args: []string{"merge", "--ff-only", "refs/zettel/origin/master"}, ExitCode: 128, Stderr: "fatal: index.lock exists"},
			want: "`git merge --ff-only refs/zettel/origin/master` exited 128:\n~~~text\nfatal: index.lock exists\n~~~"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := newRig(t)
			r.git.ffErr = tt.ffErr

			// Act
			r.sync(tt.m)
			r.sync(tt.m)

			// Assert
			if len(r.prompts.got) != 1 || !strings.Contains(r.prompts.got[0], tt.want) || !strings.Contains(r.prompts.got[0], "sha-of-refs/zettel/origin/master") {
				t.Fatalf("told %q, want one repair prompt saying %q", r.prompts.got, tt.want)
			}
			if r.prompts.origin != Origin {
				t.Fatalf("origin = %v, want %v", r.prompts.origin, Origin)
			}
			if _, ok := dlog.FindRecord(r.log.Records(), dlog.RecordQuery{Level: "info", Operation: opSync, Message: "the main checkout still cannot be fast-forwarded, as its workspace was already told"}); !ok {
				t.Fatalf("no record of the repeat left untold: %+v", r.log.Records())
			}
		})
	}
}

// coldGate is the queue's refusal of a prompt to a session parked at its
// cold gate, as prompthandler answers it.
var coldGate = &promptqueue.ColdGateRefusal{Detail: "the conversation is cold at 138,295 context tokens"}

func TestARefusedRepairSubmissionIsRecordedAtItsLevel(t *testing.T) {
	tests := []struct {
		name     string
		refusal  error
		level    string
		message  string
		wantGate any
	}{
		{name: "the main workspace parked at its cold gate", refusal: coldGate, level: "info",
			message:  "the main workspace is parked at its cold gate; the repair waits for the user to answer the gate",
			wantGate: "the conversation is cold at 138,295 context tokens"},
		{name: "any other submission failure", refusal: errors.New("prompthandler: the queue is closed"), level: "error",
			message: "could not submit the repair prompt to the main workspace; it is told on a later sweep"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := newRig(t)
			r.prompts.refusals = []error{tt.refusal}

			// Act
			r.sync(behind(1, 1))

			// Assert
			rec, ok := dlog.FindRecord(r.log.Records(), dlog.RecordQuery{Level: tt.level, Operation: opSync, Message: tt.message})
			if !ok {
				t.Fatalf("no %s record %q: %+v", tt.level, tt.message, r.log.Records())
			}
			if got := rec.Context["gate"]; got != tt.wantGate {
				t.Fatalf("gate = %v, want %v", got, tt.wantGate)
			}
		})
	}
}

func TestARepairRefusedAtTheColdGateRecordsNothingAsTold(t *testing.T) {
	// Arrange
	r := newRig(t)
	r.prompts.refusals = []error{coldGate}

	// Act
	r.sync(behind(1, 1))

	// Assert
	if told, ok := r.store.told[repoID]; ok {
		t.Fatalf("recorded %+v as told; a refusal at the cold gate tells nothing", told)
	}
}

func TestARepairRefusedAtTheColdGateIsToldOnTheSweepAfterTheGateIsAnswered(t *testing.T) {
	// Arrange: the first sweep meets the gate; the user answers it before the
	// next.
	r := newRig(t)
	r.prompts.refusals = []error{coldGate}
	r.sync(behind(1, 1))

	// Act
	r.sync(behind(1, 1))

	// Assert
	if r.prompts.attempts != 2 || len(r.prompts.got) != 1 || r.store.told[repoID].UpstreamSHA != "sha-of-refs/zettel/origin/master" {
		t.Fatalf("attempts %d, told %q, record %+v; want the second sweep to tell and record it", r.prompts.attempts, r.prompts.got, r.store.told[repoID])
	}
}

func TestANewUpstreamCommitIsToldAgain(t *testing.T) {
	// Arrange
	r := newRig(t)
	r.store.told[repoID] = mergestate.MainSyncTold{UpstreamSHA: "an-older-commit", Cause: "diverged"}

	// Act
	r.sync(behind(1, 1))

	// Assert
	if len(r.prompts.got) != 1 || r.store.told[repoID].UpstreamSHA != "sha-of-refs/zettel/origin/master" {
		t.Fatalf("told %q, record %+v; want the new commit told and recorded", r.prompts.got, r.store.told[repoID])
	}
}

func TestAClosedMainWorkspaceIsReopenedToBeTold(t *testing.T) {
	// Arrange
	r := newRig(t)
	r.store.main.Finished = true

	// Act
	r.sync(behind(1, 1))

	// Assert
	if len(r.opened) != 1 || r.opened[0] != "main-ws" || len(r.prompts.got) != 1 {
		t.Fatalf("opened %v, told %q; want the workspace reopened and told", r.opened, r.prompts.got)
	}
}

func TestNothingIsDoneWithoutTheWorkspaceOrTheServingRole(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, r *rig)
	}{
		{name: "no workspace for the main checkout", arrange: func(_ *testing.T, r *rig) { r.store.noWS = true }},
		{name: "a daemon that does not serve", arrange: func(t *testing.T, r *rig) {
			s, err := New(Deps{Store: r.store, Git: r.git, Target: r.target, Turns: r.turns, TurnMayRun: func(ids.WorkspaceID, string) (bool, error) { return false, nil },
				Open: func(context.Context, ids.WorkspaceID) error { return nil }, Notices: &briefprompttest.Meter{}, Briefs: func(string, map[string]string) (string, error) { return "", nil },
				MintKey: func(string) (string, error) { return "", nil }, Serves: func() bool { return false }, WhoServes: r.whoServes, Clock: clocktest.NewFake(t, t0), Log: r.log})
			if err != nil {
				t.Fatal(err)
			}
			r.s = s
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := newRig(t)
			tt.arrange(t, r)

			// Act
			r.sync(behind(0, 2))

			// Assert
			if len(r.git.ffs) != 0 || len(r.prompts.got) != 0 {
				t.Fatalf("fast-forwards %v, told %q; want nothing", r.git.ffs, r.prompts.got)
			}
		})
	}
}

func TestObserveKeepsOnlyEachRepositorysLatestBehindMeasure(t *testing.T) {
	// Arrange
	r := newRig(t)

	// Act
	r.s.Observe(repoID, behind(0, 1))
	r.s.Observe(repoID, behind(0, 4))
	r.s.Observe("repo-2", behind(0, 0))
	r.s.Observe("repo-3", repodivergence.Failed{Reason: "offline"})
	got := r.s.take()

	// Assert
	if len(got) != 1 || got[0].id != repoID || got[0].measure.Behind != 4 {
		t.Fatalf("take = %+v, want only repo-1's latest", got)
	}
}

func TestOverwrittenPathsReadsBothOfGitsRefusals(t *testing.T) {
	// Act
	got := overwrittenPaths("error: The following untracked working tree files would be overwritten by merge:\n\tnew.go\nPlease move or remove them before you merge.\n")

	// Assert
	if fmt.Sprint(got) != "[new.go]" {
		t.Fatalf("overwrittenPaths = %v", got)
	}
}

func TestNewRefusesAMissingCollaborator(t *testing.T) {
	// Act
	_, err := New(Deps{})

	// Assert
	if err == nil {
		t.Fatal("New(Deps{}) = nil, want refused")
	}
}
