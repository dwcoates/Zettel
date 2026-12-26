package recordlock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// holdInheritable takes the lock at PATH, which must be free.
func holdInheritable(t *testing.T, path string) *Inheritable {
	t.Helper()
	lock, err := HoldInheritable(context.Background(), path, neverStandsBy(t))
	if err != nil || lock == nil {
		t.Fatalf("HoldInheritable() = %v, %v; want a hold", lock, err)
	}
	return lock
}

func TestAnInheritableLockTakesOneHolderAtATime(t *testing.T) {
	// Arrange: its directory does not exist yet.
	path := filepath.Join(t.TempDir(), "checkout.lock")
	first := holdInheritable(t, path)

	// Act
	refused, refusedErr := TryHoldInheritable(path)
	first.LetGo()
	taken, takenErr := TryHoldInheritable(path)

	// Assert
	if refusedErr != nil || refused != nil {
		t.Fatalf("TryHoldInheritable() while held = %v, %v; want no hold and no error", refused, refusedErr)
	}
	if takenErr != nil || taken == nil {
		t.Fatalf("TryHoldInheritable() once let go = %v, %v; want a hold", taken, takenErr)
	}
	taken.LetGo()
}

func TestAnInheritableLockLastsAsLongAsTheLastCopyOfItsFile(t *testing.T) {
	// Arrange: a copy such as a child inherits.
	path := filepath.Join(t.TempDir(), "checkout.lock")
	lock := holdInheritable(t, path)
	inherited, err := syscall.Dup(int(lock.File().Fd()))
	if err != nil {
		t.Fatal(err)
	}

	// Act: this process lets go, twice.
	lock.LetGo()
	lock.LetGo()
	held, heldErr := TryHoldInheritable(path)
	if err := syscall.Close(inherited); err != nil {
		t.Fatal(err)
	}
	free, freeErr := TryHoldInheritable(path)

	// Assert
	if heldErr != nil || held != nil {
		t.Fatalf("TryHoldInheritable() under the inherited copy = %v, %v; want it still held", held, heldErr)
	}
	if freeErr != nil || free == nil {
		t.Fatalf("TryHoldInheritable() once that copy closed = %v, %v; want a hold", free, freeErr)
	}
	free.LetGo()
}

func TestHoldInheritableIsHandedTheLockWhenItsHolderLetsGo(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "checkout.lock")
	first := holdInheritable(t, path)

	// Act: the holder lets go once the second stands by.
	lock, err := HoldInheritable(context.Background(), path, first.LetGo)

	// Assert
	if err != nil || lock == nil {
		t.Fatalf("HoldInheritable() = %v, %v; want a hold", lock, err)
	}
	lock.LetGo()
}

func TestHoldInheritableStandsDownWithItsContext(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "checkout.lock")
	first := holdInheritable(t, path)
	defer first.LetGo()
	ctx, cancel := context.WithCancel(context.Background())

	// Act
	lock, err := HoldInheritable(ctx, path, cancel)

	// Assert
	if err != nil || lock != nil {
		t.Fatalf("HoldInheritable() = %v, %v; want no hold and no error", lock, err)
	}
}

func TestAnInheritableLockThatCannotBeOpenedIsAnError(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		path string
	}{
		{name: "its directory is a file", path: filepath.Join(file, "checkout.lock")},
		{name: "a directory stands at its path", path: filepath.Dir(file)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			held, holdErr := HoldInheritable(context.Background(), tt.path, neverStandsBy(t))
			tried, tryErr := TryHoldInheritable(tt.path)

			// Assert
			if holdErr == nil || held != nil || tryErr == nil || tried != nil {
				t.Fatalf("HoldInheritable() = %v, %v and TryHoldInheritable() = %v, %v; want errors", held, holdErr, tried, tryErr)
			}
		})
	}
}

func TestAnInheritableLockMakesNoDirectory(t *testing.T) {
	// Arrange.
	dir := filepath.Join(t.TempDir(), "gone")

	// Act.
	held, err := TryHoldInheritable(filepath.Join(dir, "checkout.lock"))

	// Assert.
	if _, statErr := os.Stat(dir); held != nil || !errors.Is(err, os.ErrNotExist) || !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("TryHoldInheritable = (%v, %v), the directory %v; want a not-exist error and no directory", held, err, statErr)
	}
}
