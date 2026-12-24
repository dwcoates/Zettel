package harness

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// awaitChangeBound bounds a wait that must see a write this test makes at
// once; the write is the wait's only work, so it never fails a passing run.
const awaitChangeBound = 10 * time.Second

func TestFollowFilesFollowsWhatTheWaitMustSee(t *testing.T) {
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
			got := followFiles(f)()

			// Assert
			for _, p := range want {
				if !slices.Contains(got, filepath.Clean(p)) && !slices.Contains(got, p) {
					t.Fatalf("followFiles(%s) = %v, want it to follow %s", f, got, p)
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
	wait, cancel := context.WithTimeout(context.Background(), awaitChangeBound)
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
	go func() { done <- awaitChange(t, wait, check, followFiles(link)) }()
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
	follow := followFiles(link)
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
	wait, cancel := context.WithTimeout(context.Background(), awaitChangeBound)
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
	go func() { done <- awaitChange(t, wait, check, paths) }()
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
	got := awaitChange(t, context.Background(), func() bool { return true }, paths)

	// Assert
	if !got {
		t.Fatal("awaitChange = false for a check that holds")
	}
}

// A plain write names nothing, so what to follow is not asked again for it.
func TestAWaitAsksWhatToFollowOnlyWhenNamesChange(t *testing.T) {
	cases := []struct {
		name   string
		change func(t *testing.T, log string)
		want   bool
	}{
		{name: "a record appended", change: func(t *testing.T, log string) { appendLog(t, log, "{}\n") }},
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
			appendLog(t, log, "{}\n")
			asked := 0
			follow := followFiles(log)
			paths := func() []string { asked++; return follow() }
			wait, cancel := context.WithTimeout(context.Background(), awaitChangeBound)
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
			seen := awaitChange(t, wait, check, paths)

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
	got := awaitChange(t, wait, check, followFiles(filepath.Join(t.TempDir(), "never")))

	// Assert
	if got {
		t.Fatal("awaitChange = true for a check that never held")
	}
}

func TestAWaitThatCannotBeFollowedFailsItsTest(t *testing.T) {
	// Arrange
	tb := NewRecordingTB(t, "TestWait")
	missing := filepath.Join(t.TempDir(), "missing")

	// Act
	completed := Within(func() {
		awaitChange(tb, context.Background(), func() bool { return false }, func() []string { return []string{missing} })
	})

	// Assert
	if completed || !strings.Contains(tb.Failures(), "harness: watch ["+missing+"]") {
		t.Fatalf("completed=%v failures=%q, want a fatal naming what could not be watched", completed, tb.Failures())
	}
}

func TestUntilExitEndsAtTheProcesssExitOrItsWaits(t *testing.T) {
	cases := []struct {
		name string
		end  func(cancelWait context.CancelFunc, release func())
		want error
	}{
		{name: "the process exits", end: func(_ context.CancelFunc, release func()) { release() }, want: errExited},
		{name: "the wait ends first", end: func(cancelWait context.CancelFunc, _ func()) { cancelWait() }, want: context.Canceled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a process that lives until its stdin closes.
			cmd := exec.Command("/bin/cat")
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Wait() })
			wait, cancelWait := context.WithTimeout(context.Background(), awaitChangeBound)
			defer cancelWait()
			alive, release := untilExit(wait, cmd.Process.Pid)
			defer release()

			// Act
			tc.end(cancelWait, func() { _ = stdin.Close() })
			<-alive.Done()

			// Assert
			if why := explainUntilExit(wait, alive); !errors.Is(why, tc.want) {
				t.Fatalf("the wait ended with %v, want %v", why, tc.want)
			}
		})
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
