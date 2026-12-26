package pathfollow

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/logging/kernelevent"
)

func TestAwaitAsksAtOnceAndFollowsNothingMore(t *testing.T) {
	// Arrange
	asked := 0

	// Act
	err := Await(context.Background(), dlog.NewTestLogger(), func() (bool, error) { asked++; return true, nil }, t.TempDir())

	// Assert
	if err != nil || asked != 1 {
		t.Fatalf("Await = %v after asking %d times, want nil after one", err, asked)
	}
}

func TestAwaitAsksAgainAfterAChange(t *testing.T) {
	// Arrange: the change is made by the first ask, which finds nothing yet.
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()
	made := false
	ready := func() (bool, error) {
		if !made {
			made = true
			writeFile(t, filepath.Join(dir, "f"), "x")
			return false, nil
		}
		return true, nil
	}

	// Act
	err := Await(ctx, dlog.NewTestLogger(), ready, dir)

	// Assert
	if err != nil {
		t.Fatalf("Await = %v, want nil once the change was seen", err)
	}
}

func TestAwaitEndsWithTheConditionsOwnError(t *testing.T) {
	// Arrange
	broken := errors.New("unreadable")

	// Act
	err := Await(context.Background(), dlog.NewTestLogger(), func() (bool, error) { return false, broken }, t.TempDir())

	// Assert
	if !errors.Is(err, broken) || errors.Is(err, ErrFollowFailed) {
		t.Fatalf("Await = %v, want the condition's error alone", err)
	}
}

func TestAwaitEndsWithItsContext(t *testing.T) {
	// Arrange
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err := Await(ctx, dlog.NewTestLogger(), func() (bool, error) { return false, nil }, t.TempDir())

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Await = %v, want its context's end", err)
	}
}

func TestAwaitNamesPathsItCannotFollow(t *testing.T) {
	// Arrange
	gone := filepath.Join(t.TempDir(), "gone")

	// Act
	err := Await(context.Background(), dlog.NewTestLogger(), func() (bool, error) { return false, nil }, gone)

	// Assert
	if !errors.Is(err, ErrFollowFailed) || !errors.Is(err, kernelevent.ErrNothingToWatch) {
		t.Fatalf("Await = %v, want ErrFollowFailed naming kernelevent.ErrNothingToWatch", err)
	}
}
