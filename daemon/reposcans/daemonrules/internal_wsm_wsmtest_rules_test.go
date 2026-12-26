package daemonrules

import (
	"bytes"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// TestEveryTestOpensItsStateThroughWsmtest keeps one way for a test, or a
// helper package of tests, outside wsm to open a writing state database:
// wsmtest's openers, which close it with
// its test. A package that opened its own left every one open until its test
// binary ended (internal/merge, about 1,000 of them, 2026-12-24).
func TestEveryTestOpensItsStateThroughWsmtest(t *testing.T) {
	// Arrange
	root := sourcescan.DaemonRoot(t)
	opens := regexp.MustCompile(`\bwsm\.(Open|OpenInMemory|OpenJoining)\b`)
	read := 0

	// Act
	err := repofiles.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if rel == "internal/wsm" || rel == "reposcans" {
				return filepath.SkipDir
			}
			return nil
		}
		// A package named ...test holds test helpers (watcherstoretest).
		if !strings.HasSuffix(path, ".go") || !strings.HasSuffix(path, "_test.go") && !strings.HasSuffix(filepath.Dir(path), "test") {
			return nil
		}
		src, err := repofiles.ReadFile(path)
		if err != nil {
			return err
		}
		read++

		// Assert
		for i, line := range bytes.Split(src, []byte("\n")) {
			if code, _, _ := bytes.Cut(line, []byte("//")); opens.Match(code) {
				t.Errorf("%s:%d opens a state database of its own; use wsmtest.OpenMemory, OpenFile, FreshFile or MemoryOnDemand", path, i+1)
			}
		}
		return nil
	})
	if err != nil || read == 0 {
		t.Fatalf("read %d test files of the daemon: %v", read, err)
	}
}
