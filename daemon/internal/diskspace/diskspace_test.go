package diskspace

import (
	"errors"
	"io/fs"
	"path/filepath"
	"testing"
)

func TestOfAnswersTheVolumeAPathLiesOn(t *testing.T) {
	// Arrange
	dir := t.TempDir()

	// Act
	got, err := Of(dir)

	// Assert
	if err != nil || got.TotalBytes == 0 || got.FreeBytes > got.TotalBytes {
		t.Fatalf("Of = %+v, %v; want a volume no freer than its size", got, err)
	}
}

func TestOfRefusesAPathThatIsNotThere(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "gone")

	// Act
	got, err := Of(path)

	// Assert
	if !errors.Is(err, fs.ErrNotExist) || got != (Volume{}) {
		t.Fatalf("Of = %+v, %v; want the missing path's failure", got, err)
	}
}
