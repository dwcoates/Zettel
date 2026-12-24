package kernelevent

import "testing"

// TestPathSetKeepsOneHoldOnAFileItsPathCameBackTo: inotify answers a file watched
// already with its standing registration, so a path that names another file for
// one look-up alone must not leave a hold of that look-up's behind, which would
// keep the file watched after Remove.
func TestPathSetKeepsOneHoldOnAFileItsPathCameBackTo(t *testing.T) {
	// Arrange: the path names another file for the first look-up.
	path := aFile(t, t.TempDir())
	s := newPathSet(t, path)
	looks := 0
	s.refresh = func(path string, held *Registration) (*Registration, error) {
		looks++
		if looks == 1 {
			rename(t, path, path+".kept")
			writeFile(t, path, "other")
		}
		reg, err := s.w.Refresh(path, held)
		if looks == 1 {
			rename(t, path+".kept", path)
		}
		return reg, err
	}
	if err := s.Add(path); err != nil {
		t.Fatalf("Add: %v", err)
	}

	// Act
	s.Remove(path)

	// Assert
	s.mu.Lock()
	defer s.mu.Unlock()
	if held := len(s.w.regs); held != 0 {
		t.Fatalf("%d registration(s) stand with no path watched", held)
	}
}
