package pathfollow

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/hostshortage"
	"zettel/logging/clock/clocktest"
	"zettel/logging/kernelevent"
)

// waitBound is one wait's failure bound in these tests.
const waitBound = 5 * time.Second

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func TestFollowReportsAChange(t *testing.T) {
	cases := []struct {
		name string
		// follow answers the paths to follow, made under DIR.
		follow func(t *testing.T, dir string) []string
		// change makes the change under DIR.
		change func(t *testing.T, dir string)
	}{
		{name: "an entry made in a followed directory",
			follow: func(_ *testing.T, dir string) []string { return []string{dir} },
			change: func(t *testing.T, dir string) { writeFile(t, filepath.Join(dir, "f"), "x") }},
		{name: "a followed file that grows",
			follow: func(t *testing.T, dir string) []string {
				p := filepath.Join(dir, "f")
				writeFile(t, p, "x")
				return []string{p}
			},
			change: func(t *testing.T, dir string) { appendFile(t, filepath.Join(dir, "f"), "more") }},
		{name: "a followed file made after the follow began, once its directory changed",
			follow: func(_ *testing.T, dir string) []string { return []string{dir, filepath.Join(dir, "f")} },
			change: func(t *testing.T, dir string) { writeFile(t, filepath.Join(dir, "f"), "x") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), waitBound)
			defer cancel()
			changes, stop := Follow(ctx, dlog.NewTestLogger(), tc.follow(t, dir)...)
			defer stop()

			// Act
			tc.change(t, dir)
			err := <-changes

			// Assert
			if err != nil {
				t.Fatalf("Follow reported %v, want the change", err)
			}
		})
	}
}

func TestFollowWatchesAFileMadeAfterItBegan(t *testing.T) {
	// Arrange: the file does not exist when the follow begins; making it is
	// one change, and its growth must be a second.
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()
	changes, stop := Follow(ctx, dlog.NewTestLogger(), dir, file)
	defer stop()
	writeFile(t, file, "x")
	if err := <-changes; err != nil {
		t.Fatalf("Follow reported %v, want the file made", err)
	}

	// Act
	appendFile(t, file, "more")
	err := <-changes

	// Assert
	if err != nil {
		t.Fatalf("Follow reported %v, want the growth of the file made later", err)
	}
}

func TestFollowRefusesWhenNothingItFollowsExists(t *testing.T) {
	// Arrange
	missing := filepath.Join(t.TempDir(), "missing")

	// Act
	changes, stop := Follow(context.Background(), dlog.NewTestLogger(), missing)
	defer stop()
	err := <-changes

	// Assert
	if !errors.Is(err, kernelevent.ErrNothingToWatch) {
		t.Fatalf("Follow reported %v, want ErrNothingToWatch", err)
	}
}

func TestFollowReportsTheLossOfEverythingItFollows(t *testing.T) {
	// Arrange: the one followed directory is removed.
	parent := t.TempDir()
	dir := filepath.Join(parent, "d")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()
	changes, stop := Follow(ctx, dlog.NewTestLogger(), dir)
	defer stop()

	// Act: the removal is a change, after which nothing is left to follow.
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	var err error
	for err == nil {
		err = <-changes
	}

	// Assert
	if !errors.Is(err, kernelevent.ErrNothingToWatch) {
		t.Fatalf("Follow reported %v, want ErrNothingToWatch", err)
	}
}

func TestFollowStopEndsTheWatch(t *testing.T) {
	// Arrange
	changes, stop := Follow(context.Background(), dlog.NewTestLogger(), t.TempDir())

	// Act
	stop()

	// Assert: nothing is sent once stopped.
	select {
	case err := <-changes:
		t.Fatalf("Follow sent %v after its stop", err)
	default:
	}
}

func TestMergeReportsAChangeFromEitherSource(t *testing.T) {
	for _, changed := range []int{0, 1} {
		t.Run([]string{"the first source", "the second source"}[changed], func(t *testing.T) {
			// Arrange
			dirs := []string{t.TempDir(), t.TempDir()}
			ctx, cancel := context.WithTimeout(context.Background(), waitBound)
			defer cancel()
			changes, stop := Merge(ctx, FollowPaths(dlog.NewTestLogger(), dirs[0]), FollowPaths(dlog.NewTestLogger(), dirs[1]))
			defer stop()

			// Act
			writeFile(t, filepath.Join(dirs[changed], "f"), "x")
			err := <-changes

			// Assert
			if err != nil {
				t.Fatalf("Merge reported %v, want the change", err)
			}
		})
	}
}

func TestMergeReportsASourcesError(t *testing.T) {
	// Arrange: the second source follows nothing that exists.
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()

	// Act
	changes, stop := Merge(ctx, FollowPaths(dlog.NewTestLogger(), t.TempDir()), FollowPaths(dlog.NewTestLogger(), filepath.Join(t.TempDir(), "missing")))
	defer stop()
	err := <-changes

	// Assert
	if !errors.Is(err, kernelevent.ErrNothingToWatch) {
		t.Fatalf("Merge reported %v, want ErrNothingToWatch", err)
	}
}

func TestFollowSkipsASocketAndFollowsItsDirectory(t *testing.T) {
	// Arrange: a listening unix socket beside the directory it lives in.
	dir, err := os.MkdirTemp("", "kes")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { l.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()

	// Act: follow the socket and its directory, then change the directory.
	changes, stop := Follow(ctx, dlog.NewTestLogger(), sock, dir)
	defer stop()
	writeFile(t, filepath.Join(dir, "f"), "x")
	err = <-changes

	// Assert
	if err != nil {
		t.Fatalf("Follow reported %v, want the directory's change", err)
	}
}

// scriptedFollower refuses the takes REFUSED names, counted from one, with its
// error, and takes every other for real. A take is a watch made, or, of one
// that stands, its next lookup at a change.
func scriptedFollower(refused map[int]error) func(kernelevent.Retry, ...string) (*kernelevent.Follower, error) {
	take := 0
	var lookupRefusal error
	newWatch := func() (*kernelevent.Watch, error) {
		take++
		if err := refused[take]; err != nil {
			return nil, err
		}
		return kernelevent.NewWatch()
	}
	lookup := func(w *kernelevent.Watch, path string, held *kernelevent.Registration) (*kernelevent.Registration, error) {
		if err := lookupRefusal; err != nil {
			lookupRefusal = nil
			take++
			return nil, err
		}
		return w.Refresh(path, held)
	}
	return func(retry kernelevent.Retry, paths ...string) (*kernelevent.Follower, error) {
		f, err := kernelevent.OpenFollower(newWatch, lookup, retry, paths...)
		if err == nil && refused[1] == nil {
			lookupRefusal = refused[take+1]
		}
		return f, err
	}
}

func shortageRecords(log *dlog.TestLogger) []dlog.Record {
	return dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opFollow})
}

func TestFollowOutlivesAShortageOfOpenFiles(t *testing.T) {
	cases := []struct {
		name    string
		refused map[int]error
		// change is whether a change must bring the follow to the refused take.
		change bool
	}{
		{name: "at the first watch", refused: map[int]error{1: syscall.ENFILE, 2: syscall.EMFILE}},
		{name: "at a re-watch", refused: map[int]error{2: syscall.ENFILE, 3: syscall.EMFILE}, change: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			clk, log := clocktest.NewFake(t, time.Unix(0, 0)), dlog.NewTestLogger()
			ctx, cancel := context.WithTimeout(context.Background(), waitBound)
			defer cancel()
			changes, stop := follow(ctx, clk, log, scriptedFollower(tc.refused), []string{dir})
			defer stop()

			// Act: two refusals in a row, then a watch that stands.
			if tc.change {
				writeFile(t, filepath.Join(dir, "f"), "x")
			}
			first := clk.NextAsked()
			clk.Advance(first)
			second := clk.NextAsked()
			clk.Advance(second)
			recovered := <-changes
			writeFile(t, filepath.Join(dir, "g"), "x")
			later := <-changes

			// Assert
			if first != hostshortage.Backoff(1) || second != hostshortage.Backoff(2) {
				t.Fatalf("waited %v then %v, want the shortage's backoff", first, second)
			}
			if recovered != nil || later != nil {
				t.Fatalf("reported %v then %v, want the recovery and then the later change", recovered, later)
			}
			if got := shortageRecords(log); len(got) != 2 {
				t.Fatalf("ERROR records = %+v, want one per refusal", got)
			}
		})
	}
}

func TestFollowEndsOnAFailureThatIsNoShortage(t *testing.T) {
	cases := []struct {
		name    string
		refused map[int]error
		change  bool
	}{
		{name: "at the first watch", refused: map[int]error{1: syscall.EACCES}},
		{name: "at a re-watch", refused: map[int]error{2: syscall.EACCES}, change: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			log := dlog.NewTestLogger()
			ctx, cancel := context.WithTimeout(context.Background(), waitBound)
			defer cancel()
			changes, stop := follow(ctx, clocktest.NewFake(t, time.Unix(0, 0)), log, scriptedFollower(tc.refused), []string{dir})
			defer stop()

			// Act
			if tc.change {
				writeFile(t, filepath.Join(dir, "f"), "x")
			}
			err := <-changes

			// Assert
			if !errors.Is(err, syscall.EACCES) {
				t.Fatalf("Follow reported %v, want the refusal", err)
			}
			if got := shortageRecords(log); len(got) != 0 {
				t.Fatalf("ERROR records = %+v, want none: the reader records the end", got)
			}
		})
	}
}

func TestFollowStopsDuringAShortagesWait(t *testing.T) {
	// Arrange: the first watch is refused, and its retry is never released.
	clk := clocktest.NewFake(t, time.Unix(0, 0))
	changes, stop := follow(context.Background(), clk, dlog.NewTestLogger(), scriptedFollower(map[int]error{1: syscall.ENFILE}), []string{t.TempDir()})
	clk.NextAsked()

	// Act: it returns only once the follow has ended.
	stop()

	// Assert
	select {
	case err := <-changes:
		t.Fatalf("the stopped follow reported %v, want nothing", err)
	default:
	}
}

func TestFollowRefusesToRunWithoutALogger(t *testing.T) {
	// Assert
	defer func() {
		if recover() == nil {
			t.Fatal("Follow accepted no logger, want a panic")
		}
	}()

	// Act
	Follow(context.Background(), nil, t.TempDir())
}
