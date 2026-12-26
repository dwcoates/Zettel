package goscans

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// holderSpellings are what speaking the socket holder's control protocol by
// hand looks like: passing a descriptor, or writing one of its requests or
// statuses as a literal, or comparing a grant's verb to one. They are plain
// strings: one pattern of alternatives over every Go file cost 2.6 CPU-seconds
// (2026-12-23).
var holderSpellings = []string{
	"UnixRights", `"return "`, `"accept "`, "StatusRefused byte", "StatusOK byte",
	`Verb == "take"`, `Verb == "probe"`, `Verb == "return"`, `Verb == "accept"`,
}

// speaksHolderProtocol reports whether the Go source src speaks the holder's
// protocol by hand.
func speaksHolderProtocol(src []byte) bool {
	return slices.ContainsFunc(holderSpellings, func(s string) bool { return bytes.Contains(src, []byte(s)) })
}

// TestOnlyTheSocketHolderPackageSpeaksItsProtocol pins that the holder's
// requests (take, probe, return, accept) and its status bytes are defined
// once, in zettel/logging/sockethold, which the holder program and the
// daemon both import: no other Go file passes a descriptor or spells a
// request or a status itself.
func TestOnlyTheSocketHolderPackageSpeaksItsProtocol(t *testing.T) {
	// Arrange
	root := sourcescan.RepoRoot(t)
	home := filepath.Join(root, "agent-shim", "logging", "go", "sockethold")
	scans := reposcansDir(root)
	var offenders []string

	// Act
	err := walkTrees(goTrees(t), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == home || path == scans || d.Name() == "node_modules" || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		body, err := repofiles.ReadFile(path)
		if err != nil {
			return err
		}
		if speaksHolderProtocol(body) {
			offenders = append(offenders, path)
		}
		return nil
	})

	// Assert
	if err != nil {
		t.Fatalf("walk Zettel: %v", err)
	}
	if len(offenders) > 0 {
		t.Fatalf("these files speak the socket holder's protocol themselves; use zettel/logging/sockethold: %v", offenders)
	}
}
