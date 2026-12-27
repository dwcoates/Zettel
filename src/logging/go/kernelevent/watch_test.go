package kernelevent

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestWatchReportsAChange(t *testing.T) {
	cases := []struct {
		name string
		// watched answers the path to watch, made under DIR.
		watched func(t *testing.T, dir string) string
		// change makes the change under DIR.
		change func(t *testing.T, dir string)
	}{
		{
			name:    "an entry made in a watched directory",
			watched: func(t *testing.T, dir string) string { return dir },
			change:  func(t *testing.T, dir string) { writeFile(t, filepath.Join(dir, "f"), "x") },
		},
		{
			name:    "an entry removed from a watched directory",
			watched: func(t *testing.T, dir string) string { writeFile(t, filepath.Join(dir, "f"), "x"); return dir },
			change:  func(t *testing.T, dir string) { removeFile(t, filepath.Join(dir, "f")) },
		},
		{
			name:    "a watched file that grows",
			watched: func(t *testing.T, dir string) string { p := filepath.Join(dir, "f"); writeFile(t, p, "x"); return p },
			change:  func(t *testing.T, dir string) { appendFile(t, filepath.Join(dir, "f"), "more") },
		},
		{
			name:    "a watched file that is removed",
			watched: func(t *testing.T, dir string) string { p := filepath.Join(dir, "f"); writeFile(t, p, "x"); return p },
			change:  func(t *testing.T, dir string) { removeFile(t, filepath.Join(dir, "f")) },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			w := newWatch(t, tc.watched(t, dir))
			ctx, cancel := context.WithTimeout(context.Background(), waitBound)
			defer cancel()

			// Act
			tc.change(t, dir)
			events, err := w.Wait(ctx)

			// Assert
			if err != nil || len(events) == 0 {
				t.Fatalf("Wait = %v, %v, want the change reported", events, err)
			}
		})
	}
}

func TestWatchOnADirectoryIgnoresWritesToAFileInside(t *testing.T) {
	// Arrange: a file inside the watched directory, made before the watch.
	dir := t.TempDir()
	inside := filepath.Join(dir, "f")
	writeFile(t, inside, "x")
	w := newWatch(t, dir)
	quiet, stop := context.WithCancel(context.Background())
	stop()

	// Act: a write to the file changes no entry of the directory.
	appendFile(t, inside, "more")
	_, err := w.Wait(quiet)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait = %v, want context.Canceled (no entry changed)", err)
	}
}

func TestWatchWaitTakesEveryPendingChange(t *testing.T) {
	// Arrange: two changes, both pending before the first Wait.
	dir := t.TempDir()
	w := newWatch(t, dir)
	writeFile(t, filepath.Join(dir, "a"), "x")
	writeFile(t, filepath.Join(dir, "b"), "x")
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()
	if _, err := w.Wait(ctx); err != nil {
		t.Fatalf("first Wait: %v", err)
	}
	quiet, stop := context.WithCancel(context.Background())
	stop()

	// Act: nothing changed since, so a wait on an ended context has nothing
	// pending to answer.
	_, err := w.Wait(quiet)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("second Wait = %v, want context.Canceled (no change left pending)", err)
	}
}

func TestWatchAddRefusesAMissingPath(t *testing.T) {
	// Arrange
	w, err := NewWatch()
	if err != nil {
		t.Fatalf("NewWatch: %v", err)
	}
	defer w.Close()

	// Act
	_, err = w.Add(filepath.Join(t.TempDir(), "missing"))

	// Assert
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Add = %v, want fs.ErrNotExist", err)
	}
}

func TestWatchTellsAPlainWriteFromAChangeOfNames(t *testing.T) {
	cases := []struct {
		name    string
		watched func(dir, file string) string
		change  func(t *testing.T, dir, file string)
		want    bool
	}{
		{name: "a file that grows is a plain write", watched: func(_, file string) string { return file },
			change: func(t *testing.T, _, file string) { appendFile(t, file, "more") }},
		{name: "a file removed", watched: func(_, file string) string { return file },
			change: func(t *testing.T, _, file string) { removeFile(t, file) }, want: true},
		{name: "a file renamed", watched: func(_, file string) string { return file },
			change: func(t *testing.T, _, file string) { rename(t, file, file+".1") }, want: true},
		{name: "a directory's entry made", watched: func(dir, _ string) string { return dir },
			change: func(t *testing.T, dir, _ string) { writeFile(t, filepath.Join(dir, "g"), "x") }, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			file := filepath.Join(dir, "f")
			writeFile(t, file, "x")
			w := newWatch(t, tc.watched(dir, file))
			ctx, cancel := context.WithTimeout(context.Background(), waitBound)
			defer cancel()

			// Act
			tc.change(t, dir, file)
			events, err := w.Wait(ctx)

			// Assert
			if err != nil {
				t.Fatalf("Wait = %v", err)
			}
			names := false
			for _, ev := range events {
				names = names || ev.Names
			}
			if names != tc.want {
				t.Fatalf("Wait reported a change of names: %v, want %v", names, tc.want)
			}
		})
	}
}

// flocked opens the file at PATH for writing and takes its flock.
func flocked(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = f.Close() })
	takeFlock(t, f)
	return f
}

// takeFlock takes F's flock.
func takeFlock(t *testing.T, f *os.File) {
	t.Helper()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatalf("take the flock of %s: %v", f.Name(), err)
	}
}

// A LOCK'S TWO EDGES REACH A WATCHER OF THE FILE on both platforms: it is let go
// as its holder closes the file or dies, and a holder that takes it says so by
// setting the file's times.
func TestWatchReportsTheEdgesOfAFilesLock(t *testing.T) {
	cases := []struct {
		name   string
		change func(t *testing.T, holder *os.File)
		// names is whether the report may be of a change of names.
		names bool
	}{
		{name: "its holder closes the file", change: func(t *testing.T, holder *os.File) {
			if err := holder.Close(); err != nil {
				t.Fatalf("close the holder: %v", err)
			}
		}},
		{name: "its holder sets the file's times", names: true, change: func(t *testing.T, holder *os.File) {
			now := unix.NsecToTimeval(time.Now().UnixNano())
			if err := unix.Futimes(int(holder.Fd()), []unix.Timeval{now, now}); err != nil {
				t.Fatalf("set the times: %v", err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			file := filepath.Join(t.TempDir(), "held.lock")
			writeFile(t, file, "")
			holder := flocked(t, file)
			w := newWatch(t, file)
			ctx, cancel := context.WithTimeout(context.Background(), waitBound)
			defer cancel()

			// Act
			tc.change(t, holder)
			events, err := w.Wait(ctx)

			// Assert
			if err != nil || len(events) != 1 || events[0].Names != tc.names {
				t.Fatalf("Wait = %v, %v, want one report with Names %v", events, err, tc.names)
			}
		})
	}
}

func TestWatchRefreshKeepsARegistrationWhileItsPathNamesTheSameFile(t *testing.T) {
	cases := []struct {
		name     string
		change   func(t *testing.T, file string)
		wantSame bool
		wantErr  error
	}{
		{name: "an unchanged path", change: func(*testing.T, string) {}, wantSame: true},
		{name: "a file that grew", change: func(t *testing.T, file string) { appendFile(t, file, "more") }, wantSame: true},
		{name: "a file made again under the same name", change: func(t *testing.T, file string) {
			removeFile(t, file)
			writeFile(t, file, "x")
		}},
		{name: "a file renamed over", change: func(t *testing.T, file string) {
			writeFile(t, file+".new", "x")
			rename(t, file+".new", file)
		}},
		{name: "a file removed", change: removeFile, wantErr: fs.ErrNotExist},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			file := filepath.Join(t.TempDir(), "f")
			writeFile(t, file, "x")
			w, err := NewWatch()
			if err != nil {
				t.Fatalf("NewWatch: %v", err)
			}
			defer w.Close()
			held, err := w.Add(file)
			if err != nil {
				t.Fatalf("Add: %v", err)
			}
			tc.change(t, file)

			// Act
			got, err := w.Refresh(file, held)

			// Assert
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Refresh = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && (got == held) != tc.wantSame {
				t.Fatalf("Refresh kept the registration: %v, want %v", got == held, tc.wantSame)
			}
		})
	}
}

func newWatch(t *testing.T, path string) *Watch {
	t.Helper()
	w, err := NewWatch()
	if err != nil {
		t.Fatalf("NewWatch: %v", err)
	}
	t.Cleanup(w.Close)
	if _, err := w.Add(path); err != nil {
		t.Fatalf("Add(%s): %v", path, err)
	}
	return w
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func appendFile(t *testing.T, path, body string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	if _, err := f.WriteString(body); err != nil {
		t.Fatalf("append %s: %v", path, err)
	}
}

func removeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove %s: %v", path, err)
	}
}

func rename(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatalf("rename %s: %v", from, err)
	}
}
