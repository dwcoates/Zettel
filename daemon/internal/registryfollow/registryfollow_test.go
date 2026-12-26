package registryfollow

import (
	"context"
	"errors"
	"sync"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/clock/clocktest"
)

var errScripted = errors.New("scripted failure")

// fakeStamps answers scripted registry stamps.
type fakeStamps struct {
	mu    sync.Mutex
	stamp workspacestate.RegistryStamp
	err   error
}

func (v *fakeStamps) RegistryStamp(context.Context) (workspacestate.RegistryStamp, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.stamp, v.err
}

// set stands the registry at REVISION under the others' mark OTHERS.
func (v *fakeStamps) set(revision, others int64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.stamp = stampAt(revision, others)
}

func stampAt(revision, others int64) workspacestate.RegistryStamp {
	return workspacestate.RegistryStamp{Revision: revision, Others: workspacestate.OthersMark{DataVersion: others}}
}

// fakeFollow counts follows and answers the revision the registry was read at,
// or a scripted error. followed, when set, is told of each follow.
type fakeFollow struct {
	mu    sync.Mutex
	calls int
	// stored is the revision the last follow was told stands.
	stored   int64
	stamps   *fakeStamps
	err      error
	followed chan struct{}
	// during, when set, runs before the registry is read, as a commit that
	// lands between a check's stamp and its follow does.
	during func()
}

func (f *fakeFollow) follow(ctx context.Context, stored int64) (int64, error) {
	f.mu.Lock()
	f.calls++
	f.stored = stored
	err, followed, during := f.err, f.followed, f.during
	f.mu.Unlock()
	if during != nil {
		during()
	}
	if followed != nil {
		followed <- struct{}{}
	}
	if err != nil {
		return 0, err
	}
	stamp, _ := f.stamps.RegistryStamp(ctx)
	return stamp.Revision, nil
}

func (f *fakeFollow) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// fakeChanges is a scripted commit signal: a test sends on commits, and
// watching is closed once Run has taken the watch.
type fakeChanges struct {
	commits  chan error
	watching chan struct{}
}

func (c *fakeChanges) source(context.Context) (<-chan error, func()) {
	close(c.watching)
	return c.commits, func() {}
}

type world struct {
	stamps   *fakeStamps
	follow   *fakeFollow
	changes  *fakeChanges
	log      *dlog.TestLogger
	follower *Follower
	// landed counts the follows the follower's Followed was told of.
	landed int
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{
		stamps:  &fakeStamps{stamp: stampAt(7, 1)},
		follow:  &fakeFollow{followed: make(chan struct{}, 8)},
		changes: &fakeChanges{commits: make(chan error), watching: make(chan struct{})},
		log:     dlog.NewTestLogger(),
	}
	w.follow.stamps = w.stamps
	follower, err := New(Deps{Stamps: w.stamps, Follow: w.follow.follow, Followed: func() { w.landed++ }, Changes: w.changes.source, Log: w.log})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	w.follower = follower
	return w
}

// check runs one check that must not fail.
func (w *world) check(t *testing.T) {
	t.Helper()
	if err := w.follower.Check(context.Background()); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

func (w *world) level(message string) string {
	r, _ := dlog.FindRecord(w.log.Records(), dlog.RecordQuery{Message: message})
	return r.Level
}

// TestCheckFollowsWhatAnotherDaemonMayHaveWritten covers every way the stamp
// can move from the one the roster last answered for.
func TestCheckFollowsWhatAnotherDaemonMayHaveWritten(t *testing.T) {
	tests := []struct {
		name             string
		revision, others int64
		want             bool
	}{
		{name: "nothing was committed", revision: 7, others: 1},
		{name: "another daemon wrote elsewhere", revision: 7, others: 2},
		{name: "this daemon wrote the registry", revision: 8, others: 1},
		{name: "another daemon wrote the registry", revision: 8, others: 2, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: one follow landed at revision 7.
			w := newWorld(t)
			w.check(t)
			w.stamps.set(tt.revision, tt.others)

			// Act.
			w.check(t)

			// Assert.
			if got := w.follow.count() - 1; got != 0 != tt.want {
				t.Fatalf("follows = %d, want any: %v", got, tt.want)
			}
		})
	}
}

// TestEveryFollowAfterTheFirstIsTold covers what is told that another daemon's
// write was taken: a finish waiting here on a child that finished there has no
// other edge.
func TestEveryFollowAfterTheFirstIsTold(t *testing.T) {
	tests := []struct {
		name string
		// arrange runs after the opening check, before the last one.
		arrange func(t *testing.T, w *world)
		want    int
	}{
		{name: "the opening follow alone", arrange: func(*testing.T, *world) {}, want: 0},
		{name: "another daemon's write", arrange: func(_ *testing.T, w *world) { w.stamps.set(8, 2) }, want: 1},
		{name: "a follow that did not land", arrange: func(_ *testing.T, w *world) {
			w.stamps.set(8, 2)
			w.follow.err = errScripted
		}, want: 0},
		{name: "a write the previous follow read past its stamp", arrange: func(t *testing.T, w *world) {
			w.stamps.set(8, 2)
			w.follow.during = func() { w.stamps.set(9, 3) }
			w.check(t)
			w.follow.during = nil
		}, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t)
			w.check(t)
			tt.arrange(t, w)

			// Act
			_ = w.follower.Check(context.Background())

			// Assert
			if w.landed != tt.want {
				t.Fatalf("told of %d follows, want %d", w.landed, tt.want)
			}
		})
	}
}

func TestCheckFollowsBeforeAnyFollowHasLanded(t *testing.T) {
	// Arrange.
	w := newWorld(t)

	// Act.
	w.check(t)

	// Assert: it is told the revision that stands, for a roster that may
	// already hold it.
	if got := w.follow.count(); got != 1 || w.follow.stored != 7 {
		t.Fatalf("follows = %d, the last of revision %d; want 1 of 7", got, w.follow.stored)
	}
}

// TestCheckRemembersWhatItPassedOver: another daemon's commit elsewhere, then
// this daemon's own registry write, are two moves of which neither is another
// daemon's registry write.
func TestCheckRemembersWhatItPassedOver(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.check(t)
	w.stamps.set(7, 2)
	w.check(t)

	// Act.
	w.stamps.set(8, 2)
	w.check(t)

	// Assert.
	if got := w.follow.count(); got != 1 {
		t.Fatalf("follows = %d, want the opening one alone", got)
	}
}

func TestCheckDoesNotFollowAgainAWriteTheFollowAlreadyRead(t *testing.T) {
	// Arrange: another daemon writes the registry between the stamp and the
	// follow's read, so the follow published revision 8.
	w := newWorld(t)
	w.follow.during = func() { w.stamps.set(8, 2) }
	w.check(t)
	w.follow.during = nil

	// Act.
	w.check(t)

	// Assert.
	if got := w.follow.count(); got != 1 {
		t.Fatalf("follows = %d, want 1", got)
	}
}

func TestCheckRetriesAFollowThatDidNotLand(t *testing.T) {
	// Arrange: the first follow fails.
	w := newWorld(t)
	w.follow.err = errScripted
	if err := w.follower.Check(context.Background()); !errors.Is(err, errScripted) {
		t.Fatalf("Check = %v, want the follow's failure", err)
	}
	w.follow.err = nil

	// Act: the stamp has not moved since.
	w.check(t)

	// Assert.
	if got := w.follow.count(); got != 2 {
		t.Fatalf("follows = %d, want 2", got)
	}
}

func TestCheckRecordsAnUnreadableStampAtErrorAndDoesNotFollow(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	w.stamps.err = errScripted

	// Act.
	err := w.follower.Check(context.Background())

	// Assert.
	if !errors.Is(err, errScripted) {
		t.Fatalf("Check = %v, want the read's failure", err)
	}
	if got := w.follow.count(); got != 0 {
		t.Fatalf("follows = %d, want 0", got)
	}
	if got := w.level("could not read the registry's stamp; another daemon's registry write is not followed on this commit"); got != "error" {
		t.Fatalf("the failed read was recorded at %q, want error", got)
	}
}

func TestRunChecksOnceAfterTakingItsWatch(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	// Act.
	go func() { done <- w.follower.Run(ctx) }()
	<-w.changes.watching
	<-w.follow.followed
	w.stamps.set(8, 2)
	w.changes.commits <- nil
	<-w.follow.followed
	cancel()
	err := <-done

	// Assert.
	if got := w.follow.count(); got != 2 {
		t.Fatalf("follows = %d, want 2: the opening check and the commit's", got)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run answered %v, want context.Canceled", err)
	}
}

func TestRunChecksAgainOnEveryCommit(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.follower.Run(ctx) }()
	<-w.changes.watching
	<-w.follow.followed

	// Act: two commits that another daemon made to the registry.
	for v := int64(8); v <= 9; v++ {
		w.stamps.set(v, v)
		w.changes.commits <- nil
		<-w.follow.followed
	}
	cancel()
	<-done

	// Assert.
	if got := w.follow.count(); got != 3 {
		t.Fatalf("follows = %d, want 3", got)
	}
}

func TestRunChecksAgainThroughAShortage(t *testing.T) {
	tests := []struct {
		name string
		// set scripts the refused read's answer.
		set func(w *world, err error)
		// follows is how many follows the check and its retry make.
		follows int
	}{
		{name: "at the stamp's read", follows: 1, set: func(w *world, err error) {
			w.stamps.mu.Lock()
			defer w.stamps.mu.Unlock()
			w.stamps.err = err
		}},
		{name: "at the follow", follows: 2, set: func(w *world, err error) {
			w.follow.mu.Lock()
			defer w.follow.mu.Unlock()
			w.follow.err = err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t)
			clk := clocktest.NewFake(t, time.Unix(0, 0))
			w.follower.clock = clk
			tt.set(w, syscall.ENFILE)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)

			// Act: the shortage passes, and no commit follows it.
			go func() { done <- w.follower.Run(ctx) }()
			waited := clk.NextAsked()
			tt.set(w, nil)
			clk.Advance(waited)
			for range tt.follows {
				<-w.follow.followed
			}
			cancel()
			<-done

			// Assert
			if got := dlog.FilterRecords(w.log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opCheck}); len(got) != 1 {
				t.Fatalf("ERROR records = %+v, want the one refusal", got)
			}
		})
	}
}

func TestRunEndsWithTheWatchsFailure(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	done := make(chan error, 1)
	go func() { done <- w.follower.Run(t.Context()) }()
	<-w.changes.watching

	// Act.
	w.changes.commits <- errScripted
	err := <-done

	// Assert.
	if !errors.Is(err, errScripted) {
		t.Fatalf("Run answered %v, want the watch's failure", err)
	}
}

func TestRunRecordsTheWatchsFailureAtError(t *testing.T) {
	// Arrange.
	w := newWorld(t)
	done := make(chan error, 1)
	go func() { done <- w.follower.Run(t.Context()) }()
	<-w.changes.watching

	// Act.
	w.changes.commits <- errScripted
	<-done

	// Assert.
	if got := w.level("the state file's commits could not be followed; another daemon's registry writes are no longer followed"); got != "error" {
		t.Fatalf("the failed watch was recorded at %q, want error", got)
	}
}

func TestNewRefusesAnIncompleteDeps(t *testing.T) {
	full := func() Deps {
		return Deps{Stamps: &fakeStamps{}, Follow: (&fakeFollow{}).follow, Changes: (&fakeChanges{}).source, Log: dlog.NewTestLogger()}
	}
	cases := []struct {
		name   string
		break_ func(*Deps)
	}{
		{name: "no stamps", break_: func(d *Deps) { d.Stamps = nil }},
		{name: "no follow", break_: func(d *Deps) { d.Follow = nil }},
		{name: "no changes", break_: func(d *Deps) { d.Changes = nil }},
		{name: "no log", break_: func(d *Deps) { d.Log = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			deps := full()
			tc.break_(&deps)

			// Act.
			_, err := New(deps)

			// Assert.
			if err == nil {
				t.Fatal("New accepted an incomplete Deps")
			}
		})
	}
}
