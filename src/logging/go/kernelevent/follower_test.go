package kernelevent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

// noRetry fails a test whose watch no shortage should refuse.
type noRetry struct{ t *testing.T }

func (r noRetry) Wait(_ context.Context, err error) error {
	r.t.Errorf("a shortage refused the watch: %v", err)
	return err
}

func (noRetry) Recovered() {}

// newFollower follows paths for the test.
func newFollower(t *testing.T, paths ...string) *Follower {
	t.Helper()
	f, err := NewFollower(noRetry{t}, paths...)
	if err != nil {
		t.Fatalf("NewFollower(%v): %v", paths, err)
	}
	t.Cleanup(f.Close)
	return f
}

// awaitUnder waits until PATH is among a change's paths.
func awaitUnder(t *testing.T, f *Follower, path string) Change {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()
	for {
		change, err := f.Wait(ctx)
		if err != nil {
			t.Fatalf("Wait = %v, want a change under %s", err, path)
		}
		if change.Has(path) {
			return change
		}
	}
}

func TestFollowerReportsAPlainWriteWithNothingLookedUp(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	written, other := filepath.Join(dir, "written"), filepath.Join(dir, "other")
	writeFile(t, written, "x")
	writeFile(t, other, "x")
	f := newFollower(t, dir, written, other)
	f.lookup = func(path string, _ *Registration) (*Registration, error) {
		t.Errorf("%s was looked up again for a plain write", path)
		return nil, os.ErrNotExist
	}
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()

	// Act
	appendFile(t, written, "more")
	change, err := f.Wait(ctx)

	// Assert
	if err != nil || change.Names || !slices.Equal(change.Paths, []string{written}) {
		t.Fatalf("Wait = %+v, %v, want a plain write under %s alone", change, err, written)
	}
}

func TestFollowerWatchesWhatAPathNamesNow(t *testing.T) {
	cases := []struct {
		name string
		// arrange makes the tree under DIR and answers the path that is then
		// replaced and the paths followed.
		arrange func(t *testing.T, dir string) (string, []string)
		replace func(t *testing.T, path string)
	}{
		{name: "a file made later",
			arrange: func(_ *testing.T, dir string) (string, []string) {
				p := filepath.Join(dir, "f")
				return p, []string{p, dir}
			},
			replace: func(t *testing.T, path string) { writeFile(t, path, "x") }},
		{name: "a file rotated away and made again",
			arrange: func(t *testing.T, dir string) (string, []string) {
				p := filepath.Join(dir, "f")
				writeFile(t, p, "old")
				return p, []string{dir, p}
			},
			replace: func(t *testing.T, path string) { rename(t, path, path+".1"); writeFile(t, path, "x") }},
		{name: "a file renamed over",
			arrange: func(t *testing.T, dir string) (string, []string) {
				p := filepath.Join(dir, "f")
				writeFile(t, p, "old")
				return p, []string{dir, p}
			},
			replace: func(t *testing.T, path string) { writeFile(t, path+".new", "x"); rename(t, path+".new", path) }},
		{name: "a symlink renamed over onto another file",
			arrange: func(t *testing.T, dir string) (string, []string) {
				p := filepath.Join(dir, "link")
				writeFile(t, filepath.Join(dir, "a"), "old")
				writeFile(t, filepath.Join(dir, "b"), "x")
				symlink(t, filepath.Join(dir, "a"), p)
				return p, []string{dir, p}
			},
			replace: func(t *testing.T, path string) {
				symlink(t, filepath.Join(filepath.Dir(path), "b"), path+".new")
				rename(t, path+".new", path)
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path, followed := tc.arrange(t, t.TempDir())
			f := newFollower(t, followed...)

			// Act: the replacement is reported, then a write to the file the
			// path names since.
			tc.replace(t, path)
			replaced := awaitUnder(t, f, path)
			appendFile(t, path, "more")
			awaitUnder(t, f, path)

			// Assert
			if !replaced.Names {
				t.Fatalf("the replacement was reported as a plain write: %+v", replaced)
			}
		})
	}
}

// A PATH CHANGED BETWEEN ITS LOOKUP AND ITS DIRECTORY'S WATCH is a change no
// watch reports: the file is followed before its directory is, and is made the
// moment its lookup has found nothing.
func TestFollowerSeesAPathMadeBeforeItsDirectoryIsWatched(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	f := newFollower(t, t.TempDir())
	lookup, made := f.lookup, false
	f.lookup = func(path string, held *Registration) (*Registration, error) {
		reg, err := lookup(path, held)
		if path == file && !made {
			made = true
			writeFile(t, file, "x")
		}
		return reg, err
	}

	// Act
	if err := f.Follow(file, dir); err != nil {
		t.Fatalf("Follow: %v", err)
	}
	appendFile(t, file, "more")

	// Assert
	if change := awaitUnder(t, f, file); change.Names {
		t.Fatalf("Wait = %+v, want the plain write to a file already watched", change)
	}
}

func TestFollowerFollowsAnotherSetOfPaths(t *testing.T) {
	// Arrange
	dropped, kept, added := t.TempDir(), t.TempDir(), t.TempDir()
	f := newFollower(t, dropped, kept)
	before := f.held[kept]

	// Act
	if err := f.Follow(kept, added); err != nil {
		t.Fatalf("Follow: %v", err)
	}
	writeFile(t, filepath.Join(dropped, "f"), "x")
	writeFile(t, filepath.Join(added, "f"), "x")
	change := awaitUnder(t, f, added)

	// Assert
	if !slices.Equal(change.Paths, []string{added}) {
		t.Fatalf("Wait = %+v, want only the path added", change)
	}
	if f.held[kept] != before {
		t.Fatal("the path followed all along was watched anew")
	}
}

func TestFollowerReportsEachPathOfOneFile(t *testing.T) {
	// Arrange: a file and a symlink to it, both followed.
	dir := t.TempDir()
	file, link := filepath.Join(dir, "f"), filepath.Join(dir, "link")
	writeFile(t, file, "x")
	symlink(t, file, link)
	f := newFollower(t, file, link)

	// Act
	appendFile(t, file, "more")

	// Assert: the kernel may report the two registrations one after the other.
	seen := map[string]bool{}
	for !seen[file] || !seen[link] {
		ctx, cancel := context.WithTimeout(context.Background(), waitBound)
		change, err := f.Wait(ctx)
		cancel()
		if err != nil {
			t.Fatalf("Wait = %v with %v reported, want the write under both paths", err, seen)
		}
		for _, p := range change.Paths {
			seen[p] = true
		}
	}
}

func TestFollowerReportsTheLossOfEverythingItFollows(t *testing.T) {
	// Arrange
	file := filepath.Join(t.TempDir(), "f")
	writeFile(t, file, "x")
	f := newFollower(t, file)
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()

	// Act
	removeFile(t, file)
	_, err := f.Wait(ctx)

	// Assert
	if !errors.Is(err, ErrNothingToWatch) {
		t.Fatalf("Wait = %v, want ErrNothingToWatch", err)
	}
}

func TestFollowerFailsOnALookupItCannotPassOver(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	f := newFollower(t, dir)
	refused := errors.New("EMFILE")
	f.lookup = func(string, *Registration) (*Registration, error) { return nil, refused }
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()

	// Act
	writeFile(t, filepath.Join(dir, "f"), "x")
	_, err := f.Wait(ctx)

	// Assert
	if !errors.Is(err, refused) {
		t.Fatalf("Wait = %v, want the lookup's refusal", err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s: %v", link, err)
	}
}

// atOnceRetry lets every refused try go at once.
type atOnceRetry struct{}

func (atOnceRetry) Wait(context.Context, error) error { return nil }

func (atOnceRetry) Recovered() {}

func TestFollowerOutlivesAShortageAsItsPathsAreSet(t *testing.T) {
	// Arrange: the lookup of the newly followed path is refused once.
	dir, other := t.TempDir(), t.TempDir()
	f := newFollower(t, dir)
	f.retry = atOnceRetry{}
	lookup, refusals := f.lookup, 0
	f.lookup = func(path string, held *Registration) (*Registration, error) {
		if refusals == 0 {
			refusals++
			return nil, syscall.EMFILE
		}
		return lookup(path, held)
	}
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()

	// Act
	followErr := f.Follow(dir, other)
	change, waitErr := f.Wait(ctx)

	// Assert
	if followErr != nil || waitErr != nil {
		t.Fatalf("Follow = %v, Wait = %v, want the shortage outlived", followErr, waitErr)
	}
	if !change.Names || !change.Has(dir) || !change.Has(other) {
		t.Fatalf("Wait = %+v, want every followed path with Names set", change)
	}
}

func TestFollowerRefusesToRunWithoutARetry(t *testing.T) {
	// Assert
	defer func() {
		if recover() == nil {
			t.Fatal("NewFollower accepted no retry, want a panic")
		}
	}()

	// Act
	_, _ = NewFollower(nil, t.TempDir())
}

func TestSkippedPassesOverOnlyWhatADirectoryReports(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "a missing path", err: &os.PathError{Op: "watch", Err: os.ErrNotExist}, want: true},
		{name: "an unwatchable path", err: &os.PathError{Op: "watch", Err: ErrUnwatchable}, want: true},
		{name: "a symlink replaced while opened", err: &os.PathError{Op: "watch", Err: ErrLinkReplaced}, want: true},
		{name: "any other refusal", err: &os.PathError{Op: "watch", Err: os.ErrPermission}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := skipped(tt.err)

			// Assert
			if got != tt.want {
				t.Fatalf("skipped(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
