// Package testdir locates a test's own files and the trees around them.
//
// A TEST FINDS ITS FILES FROM ITS WORKING DIRECTORY. `go test`, and the test
// runner running a prebuilt test binary, both start a test in its package's
// directory, so the working directory is the package directory by
// construction. runtime.Caller's compiled-in source path is never used: every
// Go build runs with -trimpath (internal/suites), which removes it.
package testdir

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// marker is the file, relative to the repository root, that only a Zettel
// checkout holds.
const marker = "proto/vocab/home.json"

// Here is the running test's package directory.
func Here(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("testdir: the working directory, which is the test's package directory: %v", err)
	}
	return dir
}

// RepoRoot is the Zettel repository the running test's package sits in.
func RepoRoot(t testing.TB) string {
	t.Helper()
	root, err := rootFrom(Here(t))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// rootFrom is the nearest ancestor of dir (dir included) that holds the
// marker.
func rootFrom(dir string) (string, error) {
	for at := filepath.Clean(dir); ; at = filepath.Dir(at) {
		info, err := os.Stat(filepath.Join(at, filepath.FromSlash(marker)))
		if err == nil && info.Mode().IsRegular() {
			return at, nil
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return "", fmt.Errorf("testdir: look for %q above %q: %w", marker, dir, err)
		}
		if filepath.Dir(at) == at {
			return "", fmt.Errorf("testdir: no ancestor of %q holds %q", dir, marker)
		}
	}
}
