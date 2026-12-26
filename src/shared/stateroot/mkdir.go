package stateroot

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// MkdirBelow makes DIR and each directory between it and BASE that is missing,
// and NEVER BASE itself or anything above it.
//
// ONLY THE BOOT MAKES THE STATE ROOT. Everything after it makes directories
// under the root through here, so a root that vanished stays gone: an
// os.MkdirAll on a path under it would put it back, and the daemon would then
// name it "replaced by another directory" (2026-12-26). BASE is the state root,
// or a directory the caller knows to lie at or below it.
//
// A DIR that is not below BASE is a programming error.
func MkdirBelow(base, dir string, perm fs.FileMode) error {
	rel, err := filepath.Rel(base, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		panic(fmt.Sprintf("stateroot: %q is not below %q", dir, base))
	}
	at := filepath.Clean(base)
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		at = filepath.Join(at, part)
		// os.Mkdir refuses a missing parent, so no step can make BASE.
		err := os.Mkdir(at, perm)
		if err == nil {
			continue
		}
		if !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("make %q below %q: %w", dir, base, err)
		}
		info, statErr := os.Stat(at)
		if statErr != nil {
			return fmt.Errorf("make %q below %q: %w", dir, base, statErr)
		}
		if !info.IsDir() {
			return fmt.Errorf("make %q below %q: %q is not a directory", dir, base, at)
		}
	}
	return nil
}
