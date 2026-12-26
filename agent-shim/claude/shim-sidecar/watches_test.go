package main

// watches_test.go — EVERY PATH THE LOOP WANTS IS EITHER REPORTED BY THE KERNEL
// OR LOOKED AT ONCE A SECOND, and which of the two is on record once.

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"zettel/logging/repeats/repeatstest"
	"zettel/shim-claude-sidecar/internal/logging"
)

// watchHarness is a pathWatches over a kernel the test holds.
type watchHarness struct {
	watches *pathWatches
	kernel  *fakePaths
	openErr error
	logs    repeatstest.Capture
	dir     string
}

func newWatchHarness(t *testing.T) *watchHarness {
	t.Helper()
	w := &watchHarness{kernel: newFakePaths(), dir: t.TempDir()}
	log := logging.New(&w.logs, io.Discard).With(logging.Context{Component: "watches-test"})
	w.watches = newPathWatches(func() (pathWatch, error) {
		if w.openErr != nil {
			return nil, w.openErr
		}
		return w.kernel, nil
	}, log)
	return w
}

// file makes a file to watch.
func (w *watchHarness) file(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(w.dir, name)
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
	return path
}

// stated is the path-watch records at one level.
func (w *watchHarness) stated(t *testing.T, level string) []logRecord {
	t.Helper()
	return opsAt(parseLogLines(t, w.logs.Lines()), "path-watch", level)
}

func wanted(paths ...string) map[string]bool {
	want := map[string]bool{}
	for _, path := range paths {
		want[path] = true
	}
	return want
}

func TestKeepAsksOnlyForWhatIsNewAndDropsWhatIsNotWanted(t *testing.T) {
	// Arrange.
	w := newWatchHarness(t)
	a, b, c := w.file(t, "a"), w.file(t, "b"), w.file(t, "c")
	first := w.watches.keep(wanted(b, a))

	// Act.
	second := w.watches.keep(wanted(b, c))

	// Assert.
	if !slices.Equal(first, []string{a, b}) || !slices.Equal(second, []string{c}) {
		t.Fatalf("keep answered %v and then %v, want %v and %v", first, second, []string{a, b}, []string{c})
	}
	if !slices.Equal(w.kernel.added, []string{a, b, c}) {
		t.Fatalf("the kernel was asked for %v, want each path once", w.kernel.added)
	}
	if _, watched := w.kernel.watching[a]; watched {
		t.Fatalf("%s is still watched after nobody wanted it", a)
	}
	if got := w.watches.held.Load(); got != 2 {
		t.Fatalf("held = %d, want 2", got)
	}
}

func TestARefusalIsStatedOnceAndItsEndOnce(t *testing.T) {
	// Arrange.
	w := newWatchHarness(t)
	path := w.file(t, "a")
	w.kernel.refuse[path] = syscall.EMFILE

	// Act: refused, refused again at two looks, and then taken.
	w.watches.keep(wanted(path))
	refusedHeld := w.watches.held.Load()
	looks := [][]string{w.watches.retry(), w.watches.retry()}
	delete(w.kernel.refuse, path)
	looks = append(looks, w.watches.retry(), w.watches.retry())

	// Assert: every look answers the path until it is watched, that one included.
	for i, want := range [][]string{{path}, {path}, {path}, nil} {
		if !slices.Equal(looks[i], want) {
			t.Fatalf("look %d answered %v, want %v", i, looks[i], want)
		}
	}
	if refusedHeld != 0 || w.watches.held.Load() != 1 {
		t.Fatalf("held = %d while refused and %d after, want 0 and 1", refusedHeld, w.watches.held.Load())
	}
	errs, infos := w.stated(t, "error"), w.stated(t, "info")
	if len(errs) != 1 || ctxString(t, errs[0], "path") != path {
		t.Fatalf("errors = %+v, want one naming %s", errs, path)
	}
	if len(infos) != 1 || ctxString(t, infos[0], "path") != path {
		t.Fatalf("infos = %+v, want one naming %s", infos, path)
	}
}

func TestAPathThatIsNotThereIsLookedForAndIsNoError(t *testing.T) {
	// Arrange.
	w := newWatchHarness(t)
	path := filepath.Join(w.dir, "later")
	w.watches.keep(wanted(path))

	// Act.
	before := w.watches.retry()
	w.file(t, "later")
	found := w.watches.retry()

	// Assert.
	if !slices.Equal(before, []string{path}) || !slices.Equal(found, []string{path}) {
		t.Fatalf("the looks answered %v and %v, want the path both times", before, found)
	}
	if !w.watches.reports(path) {
		t.Fatal("the path is not reported once it is there")
	}
	for _, level := range []string{"info", "warn", "error"} {
		if got := w.stated(t, level); len(got) != 0 {
			t.Fatalf("path-watch at %s = %+v, want none", level, got)
		}
	}
}

// TestAPathThatIsNotThereIsFoundByItsDirectory covers every way its directory
// comes to be reported.
func TestAPathThatIsNotThereIsFoundByItsDirectory(t *testing.T) {
	tests := []struct {
		name string
		// act has the kernel report the directory, and answers what the watches
		// did in turn.
		act func(w *watchHarness, dir, path string) []string
	}{
		{name: "the directory changed", act: func(w *watchHarness, dir, _ string) []string {
			w.kernel.changes[dir] = nil
			w.kernel.signal()
			changed, _ := w.watches.take()
			return changed
		}},
		{name: "the directory is registered anew", act: func(w *watchHarness, dir, _ string) []string { return w.watches.renew(dir) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWatchHarness(t)
			path := filepath.Join(w.dir, "later")
			w.watches.keep(wanted(w.dir, path))
			w.file(t, "later")

			// Act.
			got := tt.act(w, w.dir, path)

			// Assert.
			if !slices.Equal(got, []string{w.dir, path}) {
				t.Fatalf("answered %v, want the directory and then the path", got)
			}
			if !w.watches.reports(path) || w.watches.held.Load() != 2 {
				t.Fatalf("reports = %v, held = %d, want the path watched", w.watches.reports(path), w.watches.held.Load())
			}
		})
	}
}

func TestAPathIsFoundOnceItsDirectoryIsWantedToo(t *testing.T) {
	// Arrange: the path was made while only it was wanted.
	w := newWatchHarness(t)
	path := filepath.Join(w.dir, "later")
	w.watches.keep(wanted(path))
	w.file(t, "later")

	// Act.
	got := w.watches.keep(wanted(w.dir, path))

	// Assert.
	if !slices.Equal(got, []string{w.dir, path}) || !w.watches.reports(path) {
		t.Fatalf("keep answered %v, want the directory and the path found in it", got)
	}
}

func TestWhatIsMadeInADirectoryJustFoundIsFoundToo(t *testing.T) {
	// Arrange.
	w := newWatchHarness(t)
	dir := filepath.Join(w.dir, "made")
	path := filepath.Join(dir, "later")
	w.watches.keep(wanted(w.dir, dir, path))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	w.file(t, filepath.Join("made", "later"))
	w.kernel.changes[w.dir] = nil
	w.kernel.signal()

	// Act.
	got, _ := w.watches.take()

	// Assert.
	if !slices.Equal(got, []string{w.dir, dir, path}) {
		t.Fatalf("take answered %v, want all three", got)
	}
}

func TestAPathThatIsBackAlreadyChangedAndIsNotGone(t *testing.T) {
	// Arrange: a file was replaced, and its directory says so in the same take.
	w := newWatchHarness(t)
	path := w.file(t, "a")
	w.watches.keep(wanted(w.dir, path))
	w.kernel.changes[path] = fs.ErrNotExist
	w.kernel.changes[w.dir] = nil
	w.kernel.signal()

	// Act.
	changed, gone := w.watches.take()

	// Assert.
	if !slices.Equal(changed, []string{w.dir, path}) || len(gone) != 0 {
		t.Fatalf("take answered changed %v and gone %v, want both changed", changed, gone)
	}
}

func TestADirectorysChangeAsksNothingAboutWhatIsStillNotThere(t *testing.T) {
	// Arrange.
	w := newWatchHarness(t)
	w.watches.keep(wanted(w.dir, filepath.Join(w.dir, "later")))
	w.kernel.changes[w.dir] = nil
	w.kernel.signal()

	// Act.
	got, _ := w.watches.take()

	// Assert.
	if !slices.Equal(got, []string{w.dir}) {
		t.Fatalf("take answered %v, want the directory alone", got)
	}
}

func TestNeedLook(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, w *watchHarness)
		want    bool
	}{
		{name: "nothing is wanted", arrange: func(*testing.T, *watchHarness) {}},
		{name: "every path is reported", arrange: func(t *testing.T, w *watchHarness) { w.watches.keep(wanted(w.file(t, "a"))) }},
		{name: "the kernel refused a path", want: true, arrange: func(t *testing.T, w *watchHarness) {
			path := w.file(t, "a")
			w.kernel.refuse[path] = syscall.EMFILE
			w.watches.keep(wanted(w.dir, path))
		}},
		{name: "a path is not there and its directory is reported", arrange: func(_ *testing.T, w *watchHarness) {
			w.watches.keep(wanted(w.dir, filepath.Join(w.dir, "later")))
		}},
		{name: "a path is below a file and the file is reported", arrange: func(t *testing.T, w *watchHarness) {
			file := w.file(t, "a")
			w.watches.keep(wanted(file, filepath.Join(file, "below")))
		}},
		{name: "a path is not there and nobody asked for its directory", want: true, arrange: func(_ *testing.T, w *watchHarness) {
			w.watches.keep(wanted(filepath.Join(w.dir, "later")))
		}},
		{name: "a path is not there and its directory was refused", want: true, arrange: func(_ *testing.T, w *watchHarness) {
			w.kernel.refuse[w.dir] = syscall.EMFILE
			w.watches.keep(wanted(w.dir, filepath.Join(w.dir, "later")))
		}},
		{name: "there is no kernel set", want: true, arrange: func(t *testing.T, w *watchHarness) {
			w.openErr = syscall.ENFILE
			w.watches.keep(wanted(w.file(t, "a")))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWatchHarness(t)
			tt.arrange(t, w)

			// Act.
			got := w.watches.needLook()

			// Assert.
			if got != tt.want {
				t.Fatalf("needLook = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAPathBelowAFileIsNotThereAndIsNoError(t *testing.T) {
	// Arrange.
	w := newWatchHarness(t)
	path := filepath.Join(w.file(t, "file"), "below")

	// Act.
	w.watches.keep(wanted(path))

	// Assert.
	if w.watches.reports(path) {
		t.Fatal("a path that is not there is said to be reported")
	}
	if got := w.stated(t, "error"); len(got) != 0 {
		t.Fatalf("path-watch errors = %+v, want none", got)
	}
}

func TestAKernelSetThatWillNotOpenRefusesEveryPathOnce(t *testing.T) {
	// Arrange.
	w := newWatchHarness(t)
	a, b := w.file(t, "a"), w.file(t, "b")
	w.openErr = syscall.ENFILE

	// Act.
	w.watches.keep(wanted(a, b))
	during := w.watches.retry()
	ready := w.watches.ready()
	w.openErr = nil
	after := w.watches.retry()

	// Assert.
	if !slices.Equal(during, []string{a, b}) || !slices.Equal(after, []string{a, b}) {
		t.Fatalf("the looks answered %v and %v, want both paths both times", during, after)
	}
	if ready != nil {
		t.Fatal("a set there is none of signals")
	}
	if !w.watches.reports(a) || !w.watches.reports(b) {
		t.Fatal("the paths are not reported once the kernel answers")
	}
	if errs, infos := w.stated(t, "error"), w.stated(t, "info"); len(errs) != 1 || len(infos) != 1 {
		t.Fatalf("errors = %+v, infos = %+v, want one of each", errs, infos)
	}
}

func TestASetThatFailsIsClosedAndMadeAnew(t *testing.T) {
	// Arrange.
	w := newWatchHarness(t)
	path := w.file(t, "a")
	w.watches.keep(wanted(path))
	broken := w.kernel
	broken.changes[path] = nil
	broken.failure = errors.New("kevent: bad file descriptor")
	broken.signal()

	// Act.
	changed, _ := w.watches.take()
	w.kernel = newFakePaths()
	again := w.watches.retry()

	// Assert: what it had reported is not lost, and nothing is watched by it.
	if !slices.Equal(changed, []string{path}) {
		t.Fatalf("take answered %v, want the change reported before the failure", changed)
	}
	if !broken.closed {
		t.Fatal("the broken set was left open")
	}
	if !slices.Equal(again, []string{path}) || !w.kernel.watching[path] {
		t.Fatalf("the next look answered %v and watches %v, want %s in a new set", again, w.kernel.watching, path)
	}
	if errs := w.stated(t, "error"); len(errs) != 1 {
		t.Fatalf("errors = %+v, want one", errs)
	}
}

func TestTakeAnswersTheChangedPaths(t *testing.T) {
	tests := []struct {
		name       string
		change     error
		unwanted   bool
		want       bool
		wantGone   bool
		wantStated int
		wantHeld   int64
	}{
		{name: "it changed", want: true, wantHeld: 1},
		{name: "it is gone", change: os.ErrNotExist, wantGone: true},
		{name: "it changed and can no longer be watched", change: syscall.EMFILE, want: true, wantStated: 1},
		{name: "nobody wants it any more", unwanted: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWatchHarness(t)
			path := w.file(t, "a")
			w.watches.keep(wanted(path))
			if tt.unwanted {
				w.watches.keep(nil)
			}
			w.kernel.changes[path] = tt.change
			w.kernel.signal()
			waited := w.watches.waiting()

			// Act.
			got, gone := w.watches.take()

			// Assert.
			if !waited || w.watches.waiting() {
				t.Fatalf("waiting = %v before the take and %v after, want true and false", waited, w.watches.waiting())
			}
			if (len(got) == 1 && got[0] == path) != tt.want || (len(got) != 0) != tt.want {
				t.Fatalf("take answered %v, want the path = %v", got, tt.want)
			}
			if slices.Equal(gone, []string{path}) != tt.wantGone || (len(gone) != 0) != tt.wantGone {
				t.Fatalf("take answered %v as gone, want the path = %v", gone, tt.wantGone)
			}
			if errs := w.stated(t, "error"); len(errs) != tt.wantStated {
				t.Fatalf("errors = %+v, want %d", errs, tt.wantStated)
			}
			if held := w.watches.held.Load(); held != tt.wantHeld {
				t.Fatalf("held = %d, want %d", held, tt.wantHeld)
			}
		})
	}
}

func TestAPausedPathIsReportedOnceItIsResumed(t *testing.T) {
	// Arrange.
	w := newWatchHarness(t)
	path := w.file(t, "a")
	w.watches.keep(wanted(path))

	// Act.
	w.watches.pause(path)
	paused := w.watches.reports(path)
	w.watches.resume(path)

	// Assert.
	if paused || w.kernel.watching[path] != true || !w.watches.reports(path) {
		t.Fatalf("reports = %v while paused and %v after, want false and true", paused, w.watches.reports(path))
	}
}

func TestIsPausedTellsAPausedPathFromOneThatIsNotReported(t *testing.T) {
	tests := []struct {
		name string
		act  func(w *watchHarness, path string)
		want bool
	}{
		{name: "a path never asked for", act: func(*watchHarness, string) {}},
		{name: "a reported path", act: func(w *watchHarness, path string) { w.watches.keep(wanted(path)) }},
		{name: "a paused path", want: true, act: func(w *watchHarness, path string) {
			w.watches.keep(wanted(path))
			w.watches.pause(path)
		}},
		{name: "a resumed path", act: func(w *watchHarness, path string) {
			w.watches.keep(wanted(path))
			w.watches.pause(path)
			w.watches.resume(path)
		}},
		{name: "a refused path", act: func(w *watchHarness, path string) {
			w.openErr = errors.New("kqueue: too many open files")
			w.watches.keep(wanted(path))
			w.watches.pause(path)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			w := newWatchHarness(t)
			path := w.file(t, "a")

			// Act.
			tt.act(w, path)

			// Assert.
			if got := w.watches.isPaused(path); got != tt.want {
				t.Fatalf("isPaused = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestResumingAPathThatWasNotPausedAsksNothing(t *testing.T) {
	// Arrange.
	w := newWatchHarness(t)
	path := w.file(t, "a")
	w.watches.keep(wanted(path))

	// Act: every read of a file resumes it.
	w.watches.resume(path)
	w.watches.resume(filepath.Join(w.dir, "stranger"))

	// Assert.
	if len(w.kernel.added) != 1 {
		t.Fatalf("the kernel was asked for %v, want the path once", w.kernel.added)
	}
}

func TestAPauseThatFailsLeavesThePathReported(t *testing.T) {
	// Arrange.
	w := newWatchHarness(t)
	path := w.file(t, "a")
	w.watches.keep(wanted(path))
	w.kernel.pauseFails = errors.New("kevent: no such process")

	// Act.
	w.watches.pause(path)

	// Assert.
	if !w.watches.reports(path) || !w.kernel.watching[path] {
		t.Fatal("the path is no longer reported")
	}
	if warns := w.stated(t, "warn"); len(warns) != 1 {
		t.Fatalf("warnings = %+v, want one", warns)
	}
}

func TestRenewRegistersAPathFromNothing(t *testing.T) {
	// Arrange.
	w := newWatchHarness(t)
	path := w.file(t, "a")
	w.watches.keep(wanted(path))

	// Act.
	w.watches.renew(path)
	w.watches.renew(filepath.Join(w.dir, "stranger"))

	// Assert.
	if !slices.Equal(w.kernel.added, []string{path, path}) || !w.watches.reports(path) {
		t.Fatalf("the kernel was asked for %v, want the path twice and nothing else", w.kernel.added)
	}
}

func TestCloseEndsEveryWatch(t *testing.T) {
	// Arrange.
	w := newWatchHarness(t)
	w.watches.keep(wanted(w.file(t, "a")))

	// Act.
	w.watches.close()

	// Assert.
	if !w.kernel.closed || w.watches.held.Load() != 0 {
		t.Fatalf("closed = %v, held = %d, want true and 0", w.kernel.closed, w.watches.held.Load())
	}
}
