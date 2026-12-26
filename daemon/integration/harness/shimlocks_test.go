package harness

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
)

// lockFile makes the file NAME in DIR, holding its flock until the answered
// file is closed when HELD.
func lockFile(t *testing.T, dir, name string, held bool) *os.File {
	t.Helper()
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if held {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func TestHeldShimLocksAnswersTheHeldLocksOfItsKind(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	lockFile(t, dir, "workspace-held.lock", true)
	lockFile(t, dir, "workspace-free.lock", false)
	lockFile(t, dir, "session-held.lock", true)
	tests := []struct {
		name, kind string
		want       []string
	}{
		{"the workspace's", "workspace", []string{filepath.Join(dir, "workspace-held.lock")}},
		{"the session's", "session", []string{filepath.Join(dir, "session-held.lock")}},
		{"a kind no file has", "other", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := HeldShimLocks(dir, tt.kind)

			// Assert
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("HeldShimLocks = %v, %v, want %v", got, err, tt.want)
			}
		})
	}
}

func TestHeldShimLocksNamesALockItCannotRead(t *testing.T) {
	// Arrange: a directory where a lock file should be.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "workspace-x.lock"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := HeldShimLocks(dir, "workspace")

	// Assert
	if !errors.Is(err, syscall.EISDIR) {
		t.Fatalf("err = %v, want the open's refusal", err)
	}
}

func TestAwaitShimLockFreeEndsWhenTheHolderLetsGo(t *testing.T) {
	// Arrange
	f := lockFile(t, t.TempDir(), "workspace-x.lock", true)
	done := make(chan error, 1)

	// Act
	go func() { done <- AwaitShimLockFree(t.Context(), f.Name()) }()
	f.Close()

	// Assert
	if err := <-done; err != nil {
		t.Fatalf("AwaitShimLockFree = %v, want free", err)
	}
}

func TestAwaitShimLockFreeFailsForALockStillHeld(t *testing.T) {
	// Arrange
	f := lockFile(t, t.TempDir(), "workspace-x.lock", true)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	// Act
	err := AwaitShimLockFree(ctx, f.Name())

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want one for the lock still held", err)
	}
}

func TestAwaitShimLockFreeNamesALockItCannotRead(t *testing.T) {
	// Act
	err := AwaitShimLockFree(t.Context(), t.TempDir())

	// Assert
	if !errors.Is(err, syscall.EISDIR) {
		t.Fatalf("err = %v, want the open's refusal", err)
	}
}
