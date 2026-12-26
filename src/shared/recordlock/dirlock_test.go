package recordlock

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func neverStandsBy(t *testing.T) func() {
	return func() { t.Error("the lock was read as held elsewhere") }
}

// holdDirectory takes DIR's lock, which must be free.
func holdDirectory(t *testing.T, dir string) func() {
	t.Helper()
	release, err := HoldDirectory(context.Background(), dir, neverStandsBy(t))
	if err != nil || release == nil {
		t.Fatalf("HoldDirectory() = %v, %v; want a hold", release != nil, err)
	}
	return release
}

func TestHoldDirectoryTakesAFreeLockAndLetsItGo(t *testing.T) {
	// Arrange
	dir := t.TempDir()

	// Act
	holdDirectory(t, dir)()

	// Assert
	holdDirectory(t, dir)()
}

func TestHoldDirectoryIsHandedTheLockWhenItsHolderLetsGo(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	first := holdDirectory(t, dir)

	// Act: the holder lets go once the second stands by.
	release, err := HoldDirectory(context.Background(), dir, first)

	// Assert
	if err != nil || release == nil {
		t.Fatalf("HoldDirectory() = %v, %v; want a hold", release != nil, err)
	}
	release()
}

func TestHoldDirectoryStandsDownWithItsContext(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	first := holdDirectory(t, dir)
	defer first()
	ctx, cancel := context.WithCancel(context.Background())

	// Act
	release, err := HoldDirectory(ctx, dir, cancel)

	// Assert
	if err != nil || release != nil {
		t.Fatalf("HoldDirectory() = %v, %v; want no hold and no error", release != nil, err)
	}
}

func TestTryHoldDirectoryAnswersWithoutWaiting(t *testing.T) {
	tests := []struct {
		name     string
		absent   bool
		taken    bool
		wantHold bool
		wantErr  error
	}{
		{name: "a free lock is held", wantHold: true},
		{name: "a lock held elsewhere is left to its holder", taken: true},
		{name: "a directory that is absent is the error", absent: true, wantErr: fs.ErrNotExist},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			if tt.absent {
				dir = filepath.Join(dir, "absent")
			}
			if tt.taken {
				defer holdDirectory(t, dir)()
			}

			// Act
			release, err := TryHoldDirectory(dir)

			// Assert
			if (release != nil) != tt.wantHold || !errors.Is(err, tt.wantErr) {
				t.Fatalf("TryHoldDirectory() = %v, %v; want a hold %v and %v", release != nil, err, tt.wantHold, tt.wantErr)
			}
			if release != nil {
				release()
				holdDirectory(t, dir)()
			}
		})
	}
}

func TestHoldDirectoryRefusesADirectoryThatIsAbsent(t *testing.T) {
	// Act
	release, err := HoldDirectory(context.Background(), filepath.Join(t.TempDir(), "absent"), neverStandsBy(t))

	// Assert
	if err == nil || release != nil {
		t.Fatalf("HoldDirectory() = %v, %v; want an error", release != nil, err)
	}
}

// holdMadeDirectory takes the lock of DIR, made for it, which must be free.
func holdMadeDirectory(t *testing.T, dir string) func() error {
	t.Helper()
	release, err := HoldMadeDirectory(context.Background(), dir, neverStandsBy(t))
	if err != nil || release == nil {
		t.Fatalf("HoldMadeDirectory() = %v, %v; want a hold", release != nil, err)
	}
	return release
}

func TestAMadeDirectoryGoesWithItsHold(t *testing.T) {
	tests := []struct {
		name string
		// left is a directory a crashed holder left standing.
		left bool
	}{
		{name: "one made for the hold"},
		{name: "one a crashed holder left", left: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := filepath.Join(t.TempDir(), "gate")
			if tt.left {
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			release := holdMadeDirectory(t, dir)

			// Act
			err := release()

			// Assert
			if err != nil {
				t.Fatalf("release() = %v", err)
			}
			if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("stat the directory = %v, want it removed", err)
			}
		})
	}
}

// TestAWaiterHoldsTheDirectoryThatStandsNow: the waiter opened the directory
// the holder removed, and a hold of that one would keep nobody out.
func TestAWaiterHoldsTheDirectoryThatStandsNow(t *testing.T) {
	// Arrange
	dir := filepath.Join(t.TempDir(), "gate")
	first := holdMadeDirectory(t, dir)

	// Act: the holder lets go once the second stands by.
	release, err := HoldMadeDirectory(context.Background(), dir, func() {
		if err := first(); err != nil {
			t.Errorf("release() = %v", err)
		}
	})

	// Assert: a third caller meets the lock at the same path.
	if err != nil || release == nil {
		t.Fatalf("HoldMadeDirectory() = %v, %v; want a hold", release != nil, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	third, err := HoldMadeDirectory(ctx, dir, cancel)
	if err != nil || third != nil {
		t.Fatalf("a second hold of the directory = %v, %v; want none", third != nil, err)
	}
}

func TestAMadeDirectorysReleaseAnswersWhyItCouldNotRemoveIt(t *testing.T) {
	// Arrange
	dir := filepath.Join(t.TempDir(), "gate")
	release := holdMadeDirectory(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "left"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	err := release()

	// Assert
	if err == nil {
		t.Fatal("release() answered nil for a directory it could not remove")
	}
	holdDirectory(t, dir)()
}

func TestHoldMadeDirectoryRefusesADirectoryItCannotMakeOrOpen(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T) string
		cause   error
	}{
		{name: "no parent stands", cause: fs.ErrNotExist, arrange: func(t *testing.T) string {
			return filepath.Join(t.TempDir(), "absent", "gate")
		}},
		{name: "a directory no one may open", cause: fs.ErrPermission, arrange: func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "gate")
			if err := os.Mkdir(dir, 0); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := tt.arrange(t)

			// Act
			release, err := HoldMadeDirectory(context.Background(), dir, neverStandsBy(t))

			// Assert
			if release != nil || !errors.Is(err, tt.cause) {
				t.Fatalf("HoldMadeDirectory() = %v, %v; want %v", release != nil, err, tt.cause)
			}
		})
	}
}

func TestTryHoldMadeDirectoryAnswersWithoutWaiting(t *testing.T) {
	tests := []struct {
		name  string
		taken bool
	}{
		{name: "a free lock is held"},
		{name: "a lock held elsewhere is left to its holder", taken: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := filepath.Join(t.TempDir(), "gate")
			letGo := func() error { return nil }
			if tt.taken {
				letGo = holdMadeDirectory(t, dir)
			}

			// Act
			release, err := TryHoldMadeDirectory(dir)

			// Assert
			if err != nil || (release == nil) != tt.taken {
				t.Fatalf("TryHoldMadeDirectory() = %v, %v; want a hold %v", release != nil, err, !tt.taken)
			}
			if again, err := TryHoldMadeDirectory(dir); err != nil || again != nil {
				t.Fatalf("a second try = %v, %v; want none", again != nil, err)
			}
			if release != nil {
				letGo = release
			}
			if err := letGo(); err != nil {
				t.Fatalf("release() = %v", err)
			}
			if err := holdMadeDirectory(t, dir)(); err != nil {
				t.Fatalf("release() of the next hold = %v", err)
			}
		})
	}
}

func TestTryHoldMadeDirectoryAnswersWhyItCouldNotLock(t *testing.T) {
	// Arrange: no parent stands.
	dir := filepath.Join(t.TempDir(), "absent", "gate")

	// Act
	release, err := TryHoldMadeDirectory(dir)

	// Assert
	if release != nil || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("TryHoldMadeDirectory() = %v, %v; want %v", release != nil, err, fs.ErrNotExist)
	}
}
