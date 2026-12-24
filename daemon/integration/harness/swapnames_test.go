package harness

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSwapNamesExchangesALinkAndADirectory(t *testing.T) {
	// Arrange
	root := t.TempDir()
	dir, link := filepath.Join(root, "dir"), filepath.Join(root, "link")
	mkdir(t, dir)
	if err := os.Symlink("elsewhere", link); err != nil {
		t.Fatal(err)
	}

	// Act
	err := swapNames(dir, link)

	// Assert
	info, statErr := os.Lstat(link)
	target, readErr := os.Readlink(dir)
	if err != nil || statErr != nil || !info.IsDir() || readErr != nil || target != "elsewhere" {
		t.Fatalf("swapNames = %v, leaving the link %v (%v) and the directory a link to %q (%v)", err, info, statErr, target, readErr)
	}
}

func TestSwapNamesFailsWhenEitherIsMissing(t *testing.T) {
	// Arrange
	dir := t.TempDir()

	// Act
	err := swapNames(dir, dir+".missing")

	// Assert
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("swapNames = %v, want what is missing refused", err)
	}
}
