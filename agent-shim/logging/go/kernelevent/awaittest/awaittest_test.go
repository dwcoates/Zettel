package awaittest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/logging/clock/clocktest"
)

// changeBound bounds a wait that must see a write this test makes at once; the
// write is the wait's only work, so it never fails a passing run.
const changeBound = 10 * time.Second

// awaited is Change with a test's own retry, failing t on a watch that failed.
func awaited(t *testing.T, ctx context.Context, check func() bool, paths func() []string) bool {
	t.Helper()
	held, err := Change(ctx, NewRetry(t.Logf), check, paths)
	if err != nil {
		t.Errorf("Change: %v", err)
	}
	return held
}

func TestFilesFollowsWhatTheWaitMustSee(t *testing.T) {
	tests := []struct {
		name string
		// arrange lays out the tree under root and answers the file waited on
		// and the paths the wait must follow.
		arrange func(t *testing.T, root string) (string, []string)
	}{
		{
			name: "a file and its directory",
			arrange: func(t *testing.T, root string) (string, []string) {
				f := filepath.Join(root, "a.log")
				return f, []string{f, root}
			},
		},
		{
			name: "a file whose directories are not made yet, up to the first that is",
			arrange: func(t *testing.T, root string) (string, []string) {
				f := filepath.Join(root, "x", "y", "a.log")
				return f, []string{f, filepath.Join(root, "x", "y"), filepath.Join(root, "x"), root}
			},
		},
		{
			name: "a link whose target is not written yet, through its target's directory",
			arrange: func(t *testing.T, root string) (string, []string) {
				link := filepath.Join(root, "emacs", "webapp.log")
				target := filepath.Join(root, "logs", "webapp-1.log")
				mkdir(t, filepath.Dir(link), filepath.Dir(target))
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
				return link, []string{link, filepath.Dir(link), target, filepath.Dir(target)}
			},
		},
		{
			name: "a relative link, resolved against the link's directory",
			arrange: func(t *testing.T, root string) (string, []string) {
				link := filepath.Join(root, "emacs", "webapp.log")
				mkdir(t, filepath.Dir(link), filepath.Join(root, "logs"))
				if err := os.Symlink("../logs/webapp-1.log", link); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(root, "emacs", "..", "logs", "webapp-1.log")
				return link, []string{link, filepath.Dir(link), filepath.Clean(target), filepath.Join(root, "logs")}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f, want := tt.arrange(t, t.TempDir())

			// Act
			got := Files(f)()

			// Assert
			for _, p := range want {
				if !slices.Contains(got, filepath.Clean(p)) && !slices.Contains(got, p) {
					t.Fatalf("Files(%s) = %v, want it to follow %s", f, got, p)
				}
			}
		})
	}
}

// TestAWaitOnADanglingLinkSeesItsTargetWritten pins 2026-11-15 06:31: a wait
// taken on a workspace sink link before its target existed never saw the
// target written, and ran out its bound with the record standing.
func TestAWaitOnADanglingLinkSeesItsTargetWritten(t *testing.T) {
	// Arrange
	root := t.TempDir()
	link := filepath.Join(root, "emacs", "webapp.log")
	target := filepath.Join(root, "logs", "webapp-1.log")
	mkdir(t, filepath.Dir(link), filepath.Dir(target))
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(context.Background(), changeBound)
	defer cancel()
	looked := make(chan struct{}, 1)
	check := func() bool {
		select {
		case looked <- struct{}{}:
		default:
		}
		_, err := os.Stat(link)
		return err == nil
	}
	done := make(chan bool, 1)

	// Act
	go func() { done <- awaited(t, wait, check, Files(link)) }()
	<-looked
	if err := os.WriteFile(target, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Assert
	if !<-done {
		t.Fatal("the wait never saw the link's target written")
	}
}

// A LINK RENAMED INTO PLACE WHILE THE ROUND'S WATCH WAS TAKEN: its watch on
// the link found nothing, the directory's watch was taken after the link
// appeared, and the target's first write went unreported (2026-11-15 20:19).
// The first round's paths stand for that watch: the directory alone, with the
// link made before the watch is.
func TestAWaitSeesATargetLinkedWhileItsWatchWasTaken(t *testing.T) {
	// Arrange
	root := t.TempDir()
	link := filepath.Join(root, "emacs", "webapp.log")
	target := filepath.Join(root, "logs", "webapp-1.log")
	mkdir(t, filepath.Dir(link), filepath.Dir(target))
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	follow := Files(link)
	linked := false
	paths := func() []string {
		if linked {
			return follow()
		}
		linked = true
		if err := os.Symlink(target, link); err != nil {
			t.Error(err)
		}
		return []string{filepath.Dir(link)}
	}
	wait, cancel := context.WithTimeout(context.Background(), changeBound)
	defer cancel()
	// The first look precedes every watch, so the target is written after the
	// second, which the watch taken mid-link must cover.
	looks := 0
	looked := make(chan struct{})
	check := func() bool {
		if looks++; looks == 2 {
			close(looked)
		}
		info, err := os.Stat(link)
		return err == nil && info.Size() > 0
	}
	done := make(chan bool, 1)

	// Act
	go func() { done <- awaited(t, wait, check, paths) }()
	<-looked
	if err := os.WriteFile(target, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Assert
	if !<-done {
		t.Fatal("the wait never saw the target written after its link appeared mid-round")
	}
}

func TestAWaitAlreadySatisfiedFollowsNothing(t *testing.T) {
	// Arrange
	paths := func() []string {
		t.Error("a satisfied wait asked what to follow")
		return []string{t.TempDir()}
	}

	// Act
	got := awaited(t, context.Background(), func() bool { return true }, paths)

	// Assert
	if !got {
		t.Fatal("Change = false for a check that holds")
	}
}

// A plain write names nothing, so what to follow is not asked again for it.
func TestAWaitAsksWhatToFollowOnlyWhenNamesChange(t *testing.T) {
	cases := []struct {
		name   string
		change func(t *testing.T, log string)
		want   bool
	}{
		{name: "a record appended", change: func(t *testing.T, log string) { appendRecord(t, log) }},
		{name: "the log renamed away", change: func(t *testing.T, log string) {
			if err := os.Rename(log, log+".1"); err != nil {
				t.Fatal(err)
			}
		}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			log := filepath.Join(t.TempDir(), "daemon.log")
			appendRecord(t, log)
			asked := 0
			follow := Files(log)
			paths := func() []string { asked++; return follow() }
			wait, cancel := context.WithTimeout(context.Background(), changeBound)
			defer cancel()
			looks, askedBefore := 0, 0
			check := func() bool {
				if looks++; looks == 2 {
					askedBefore = asked
					tc.change(t, log)
				}
				return looks == 3
			}

			// Act
			seen := awaited(t, wait, check, paths)

			// Assert
			if !seen {
				t.Fatal("the wait never looked again after the change")
			}
			if again := asked > askedBefore; again != tc.want {
				t.Fatalf("the wait asked again what to follow: %v, want %v", again, tc.want)
			}
		})
	}
}

func TestAWaitEndsWithItsContext(t *testing.T) {
	// Arrange
	wait, cancel := context.WithCancel(context.Background())
	looks := 0
	check := func() bool {
		if looks++; looks == 2 {
			cancel()
		}
		return false
	}

	// Act
	got := awaited(t, wait, check, Files(filepath.Join(t.TempDir(), "never")))

	// Assert
	if got {
		t.Fatal("Change = true for a check that never held")
	}
}

// A process that did what was waited for and then exited did it all the same.
func TestAWaitLooksOnceMoreWhenItsContextEnds(t *testing.T) {
	// Arrange: the context ends at the look the watch is under, and only the
	// next look finds what was waited for. No file changes.
	wait, cancel := context.WithCancel(context.Background())
	looks := 0
	check := func() bool {
		if looks++; looks == 2 {
			cancel()
		}
		return looks == 3
	}

	// Act
	got := awaited(t, wait, check, Files(filepath.Join(t.TempDir(), "never")))

	// Assert
	if !got {
		t.Fatal("Change = false for a check that held when the context ended")
	}
}

func TestAWaitThatCannotBeFollowedAnswersWhatItCouldNotWatch(t *testing.T) {
	// Arrange
	missing := filepath.Join(t.TempDir(), "missing")

	// Act
	held, err := Change(context.Background(), NewRetry(t.Logf), func() bool { return false }, func() []string { return []string{missing} })

	// Assert
	if held || err == nil || !strings.Contains(err.Error(), "watch ["+missing+"]") {
		t.Fatalf("Change = %v, %v; want an error naming what could not be watched", held, err)
	}
}

// A service's warn and error records are in its warnings file alone.
func TestAWaitOnALogSeesARecordOfEitherFile(t *testing.T) {
	for _, tc := range []struct{ name, file string }{
		{name: "the log", file: "store.log"},
		{name: "its warnings file", file: "store.warn.log"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			written := filepath.Join(dir, tc.file)
			wait, cancel := context.WithTimeout(context.Background(), changeBound)
			defer cancel()
			looks := 0
			check := func() bool {
				// The second look is the first under the watch.
				if looks++; looks == 2 {
					appendRecord(t, written)
				}
				return looks == 3
			}

			// Act
			seen := awaited(t, wait, check, Log(filepath.Join(dir, "store.log")))

			// Assert
			if !seen {
				t.Fatalf("the wait never looked again after a record in %s", tc.file)
			}
		})
	}
}

func TestUntilEndsWithItsProcessOrItsParent(t *testing.T) {
	errGone := errors.New("the process exited")
	for _, tc := range []struct {
		name string
		end  func(cancelParent context.CancelFunc, exited chan struct{})
		want error
	}{
		{name: "the process exits", end: func(_ context.CancelFunc, exited chan struct{}) { close(exited) }, want: errGone},
		{name: "the parent ends first", end: func(cancelParent context.CancelFunc, _ chan struct{}) { cancelParent() }, want: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			parent, cancelParent := context.WithCancel(context.Background())
			defer cancelParent()
			exited := make(chan struct{})
			alive, release := Until(parent, exited, errGone)
			defer release()

			// Act
			tc.end(cancelParent, exited)
			<-alive.Done()

			// Assert
			if why := context.Cause(alive); !errors.Is(why, tc.want) {
				t.Fatalf("the wait ended with %v, want %v", why, tc.want)
			}
		})
	}
}

func TestARetryTriesAgainAfterItsPauseOrEndsWithItsContext(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(clk *clocktest.Fake, cancel context.CancelFunc)
		want error
	}{
		{name: "the pause passes", end: func(clk *clocktest.Fake, _ context.CancelFunc) { clk.Advance(shortagePause) }},
		{name: "the wait ends first", end: func(_ *clocktest.Fake, cancel context.CancelFunc) { cancel() }, want: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			clk := clocktest.NewFake(t, time.Now())
			var said []string
			r := retry{clock: clk, logf: func(format string, _ ...any) { said = append(said, format) }}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)

			// Act
			go func() { done <- r.Wait(ctx, syscall.ENFILE) }()
			clk.AwaitArmed(shortagePause)
			tc.end(clk, cancel)
			err := <-done

			// Assert
			if !errors.Is(err, tc.want) {
				t.Fatalf("Wait = %v, want %v", err, tc.want)
			}
			if len(said) != 1 {
				t.Fatalf("the retry said %q, want the one refusal", said)
			}
		})
	}
}

func appendRecord(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{}\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}
