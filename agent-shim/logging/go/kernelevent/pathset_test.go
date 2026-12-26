package kernelevent

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPathSetReportsWhichPathChanged(t *testing.T) {
	cases := []struct {
		name string
		// watched answers the path to watch, made under DIR.
		watched func(t *testing.T, dir string) string
		change  func(t *testing.T, path string)
		// refused is whether the report says the path is watched no more.
		refused error
	}{
		{name: "a file that grows", watched: aFile, change: func(t *testing.T, path string) { appendFile(t, path, "more") }},
		{name: "a file cut short", watched: aFile, change: func(t *testing.T, path string) {
			if err := os.Truncate(path, 0); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a file renamed over", watched: aFile, change: func(t *testing.T, path string) {
			writeFile(t, path+".new", "y")
			rename(t, path+".new", path)
		}},
		{name: "a file removed", watched: aFile, change: removeFile, refused: fs.ErrNotExist},
		{name: "an entry made in a directory", watched: aDirectory, change: func(t *testing.T, path string) { writeFile(t, filepath.Join(path, "f"), "x") }},
		{name: "a directory removed", watched: aDirectory, change: removeFile, refused: fs.ErrNotExist},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			path := tc.watched(t, dir)
			other := filepath.Join(dir, "other")
			writeFile(t, other, "x")
			s := newPathSet(t, path, other)

			// Act
			tc.change(t, path)
			changed := takeReported(t, s, path)

			// Assert
			if err := changed[path]; !errors.Is(err, tc.refused) || (err == nil) != (tc.refused == nil) {
				t.Fatalf("%s was reported with %v, want %v", path, err, tc.refused)
			}
			if _, reported := changed[other]; reported {
				t.Fatalf("Take = %v, want nothing of the path that did not change", changed)
			}
		})
	}
}

func TestPathSetWatchesAPathAddedWhileItWaits(t *testing.T) {
	// Arrange: the kernel is being waited on, which a first report shows.
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	writeFile(t, first, "x")
	writeFile(t, second, "x")
	s := newPathSet(t, first)
	appendFile(t, first, "more")
	takeReported(t, s, first)

	// Act
	if err := s.Add(second); err != nil {
		t.Fatalf("Add: %v", err)
	}
	appendFile(t, second, "more")
	changed := takeReported(t, s, second)

	// Assert
	if err := changed[second]; err != nil {
		t.Fatalf("the added path was reported with %v, want its change", err)
	}
}

func TestPathSetWatchesTheFileThatReplacedOne(t *testing.T) {
	// Arrange: the replacement is reported, and then written to.
	path := aFile(t, t.TempDir())
	s := newPathSet(t, path)
	writeFile(t, path+".new", "y")
	rename(t, path+".new", path)
	takeReported(t, s, path)

	// Act
	appendFile(t, path, "more")
	changed := takeReported(t, s, path)

	// Assert
	if err := changed[path]; err != nil {
		t.Fatalf("the replacement was reported with %v, want its growth", err)
	}
}

func TestPathSetReportsNothingOfAPathItWasToldToLeave(t *testing.T) {
	cases := []struct {
		name  string
		leave func(s *PathSet, path string) error
	}{
		{name: "a path removed", leave: func(s *PathSet, path string) error { s.Remove(path); return nil }},
		{name: "a path paused", leave: (*PathSet).Pause},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: another path of the same set changes afterwards, so its
			// report arrives after the first's would have.
			dir := t.TempDir()
			left, kept := filepath.Join(dir, "left"), filepath.Join(dir, "kept")
			writeFile(t, left, "x")
			writeFile(t, kept, "x")
			s := newPathSet(t, left, kept)
			if err := tc.leave(s, left); err != nil {
				t.Fatalf("leaving the path: %v", err)
			}

			// Act
			appendFile(t, left, "more")
			appendFile(t, kept, "more")
			changed := takeReported(t, s, kept)

			// Assert
			if _, reported := changed[left]; reported {
				t.Fatalf("Take = %v, want nothing of the path left", changed)
			}
		})
	}
}

func TestPathSetReportsAPausedPathAgainOnceAdded(t *testing.T) {
	cases := []struct {
		name string
		// meanwhile changes the path while it is paused.
		meanwhile func(t *testing.T, path string)
	}{
		{name: "the same file", meanwhile: func(*testing.T, string) {}},
		{name: "a file that replaced it meanwhile", meanwhile: func(t *testing.T, path string) {
			writeFile(t, path+".new", "y")
			rename(t, path+".new", path)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path := aFile(t, t.TempDir())
			s := newPathSet(t, path)
			if err := s.Pause(path); err != nil {
				t.Fatalf("Pause: %v", err)
			}
			tc.meanwhile(t, path)
			if err := s.Add(path); err != nil {
				t.Fatalf("Add: %v", err)
			}

			// Act
			appendFile(t, path, "more")
			changed := takeReported(t, s, path)

			// Assert
			if err := changed[path]; err != nil {
				t.Fatalf("the path was reported with %v, want its change", err)
			}
		})
	}
}

func TestPathSetAddRefusesAMissingPath(t *testing.T) {
	// Arrange
	s := newPathSet(t)

	// Act
	err := s.Add(filepath.Join(t.TempDir(), "missing"))

	// Assert
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Add = %v, want fs.ErrNotExist", err)
	}
}

func TestPathSetWatchesAFileReplacedWhileItWasBeingRegistered(t *testing.T) {
	// Arrange: the first look-up's file is renamed over before Add goes on, so
	// its registration is of a file the path no longer names.
	path := aFile(t, t.TempDir())
	s := newPathSet(t)
	looks := 0
	s.refresh = func(path string, held *Registration) (*Registration, error) {
		reg, err := s.w.Refresh(path, held)
		if looks++; looks == 1 {
			writeFile(t, path+".new", "y")
			rename(t, path+".new", path)
		}
		return reg, err
	}
	if err := s.Add(path); err != nil {
		t.Fatalf("Add: %v", err)
	}

	// Act
	appendFile(t, path, "more")
	changed := takeReported(t, s, path)

	// Assert
	if err := changed[path]; err != nil {
		t.Fatalf("the replacement was reported with %v, want its growth", err)
	}
}

func TestPathSetReportsEveryPathOfOneFile(t *testing.T) {
	// Arrange: two names of one file, which inotify gives one registration.
	path := aFile(t, t.TempDir())
	other := path + ".link"
	if err := os.Link(path, other); err != nil {
		t.Fatalf("link: %v", err)
	}
	s := newPathSet(t, path, other)

	// Act: a write, and another once one name is watched no more.
	appendFile(t, path, "more")
	first := map[string]error{}
	for len(first) < 2 {
		awaitReady(t, s)
		changed, err := s.Take()
		if err != nil {
			t.Fatalf("Take: %v", err)
		}
		for name, refusal := range changed {
			first[name] = refusal
		}
	}
	s.Remove(path)
	appendFile(t, path, "yet more")
	second := takeReported(t, s, other)
	s.mu.Lock()
	watched := false
	for _, reg := range s.w.regs {
		watched = watched || reg == s.regs[other]
	}
	s.mu.Unlock()

	// Assert
	for name, refusal := range first {
		if refusal != nil {
			t.Errorf("%s was reported with %v, want its growth", name, refusal)
		}
	}
	if err := second[other]; err != nil {
		t.Errorf("the name left was reported with %v, want its growth", err)
	}
	if !watched {
		// The first write is closed after it is made, so a report of its own can
		// still be what came second.
		t.Error("the name left is watched no more")
	}
	if _, reported := second[path]; reported {
		t.Error("a removed name was reported")
	}
}

func TestPathSetAnswersARefusalAndTakesThePathAgain(t *testing.T) {
	// Arrange: the host refuses the first look-up alone.
	path := aFile(t, t.TempDir())
	s := newPathSet(t)
	refusal := errors.New("too many open files in system")
	s.refresh = func(string, *Registration) (*Registration, error) { return nil, refusal }
	if err := s.Add(path); !errors.Is(err, refusal) {
		t.Fatalf("Add = %v, want the refusal", err)
	}
	s.refresh = s.w.Refresh

	// Act
	if err := s.Add(path); err != nil {
		t.Fatalf("the second Add: %v", err)
	}
	appendFile(t, path, "more")
	changed := takeReported(t, s, path)

	// Assert
	if err := changed[path]; err != nil {
		t.Fatalf("the path was reported with %v, want its change", err)
	}
}

func TestPathSetForgetsARefusalReportedOfAPathAddedSince(t *testing.T) {
	// Arrange: the file is removed, which is reported with a refusal, and is
	// made and added again before the report is taken.
	path := aFile(t, t.TempDir())
	s := newPathSet(t, path)
	removeFile(t, path)
	awaitReady(t, s)
	writeFile(t, path, "again")

	// Act
	if err := s.Add(path); err != nil {
		t.Fatalf("Add: %v", err)
	}
	changed, err := s.Take()

	// Assert
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	if refusal, reported := changed[path]; !reported || refusal != nil {
		t.Fatalf("Take = %v, want the path changed and watched", changed)
	}
}

func TestPathSetReportsTheWaitsOwnFailure(t *testing.T) {
	// Arrange
	s := newPathSet(t)
	failure := errors.New("the queue is gone")

	// Act
	kept := s.note(nil, failure)
	_, err := s.Take()

	// Assert
	if !kept || !errors.Is(err, failure) {
		t.Fatalf("note = %v and Take = %v, want the failure to be there to take", kept, err)
	}
}

func aFile(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "file")
	writeFile(t, path, "x")
	return path
}

func aDirectory(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "dir")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func newPathSet(t *testing.T, paths ...string) *PathSet {
	t.Helper()
	s, err := NewPathSet()
	if err != nil {
		t.Fatalf("NewPathSet: %v", err)
	}
	t.Cleanup(s.Close)
	for _, path := range paths {
		if err := s.Add(path); err != nil {
			t.Fatalf("Add(%s): %v", path, err)
		}
	}
	return s
}

// awaitReady waits until S has something to take.
func awaitReady(t *testing.T, s *PathSet) {
	t.Helper()
	bound := time.NewTimer(waitBound)
	defer bound.Stop()
	select {
	case <-s.Ready():
	case <-bound.C:
		t.Fatal("the set reported nothing")
	}
}

// takeReported takes reports until one is of PATH, and answers all of them.
func takeReported(t *testing.T, s *PathSet, path string) map[string]error {
	t.Helper()
	all := map[string]error{}
	for {
		awaitReady(t, s)
		changed, err := s.Take()
		if err != nil {
			t.Fatalf("Take: %v", err)
		}
		for p, refusal := range changed {
			all[p] = refusal
		}
		if _, reported := all[path]; reported {
			return all
		}
	}
}
