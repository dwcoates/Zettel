package daemonaddr

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"zettel/daemon/internal/atomicfile"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/kernelevent"
)

// nextBound is one wait's failure bound in these tests: the kernel's report
// of a rename, which arrives within milliseconds.
const nextBound = 5 * time.Second

func publishAt(t *testing.T, addrPath, body string) {
	t.Helper()
	if err := atomicfile.Replace(addrPath, []byte(body), atomicfile.Options{Mode: 0o644}); err != nil {
		t.Fatal(err)
	}
}

func TestMarkWaitsForTheAdvertisementToChange(t *testing.T) {
	const first = "127.0.0.1:5000\npid=7\n"
	tests := []struct {
		name string
		// before is what daemon.addr holds at the mark, empty for no file.
		before string
		change func(t *testing.T, addrPath string)
	}{
		{name: "the first daemon publishes", change: func(t *testing.T, p string) { publishAt(t, p, first) }},
		{name: "the next daemon publishes over a dead one's", before: first, change: func(t *testing.T, p string) { publishAt(t, p, "127.0.0.1:5000\npid=8\n") }},
		{name: "a daemon withdraws", before: first, change: func(t *testing.T, p string) {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, when := range []string{"before the wait", "during the wait"} {
				t.Run(when, func(t *testing.T) {
					// Arrange
					addrPath := filepath.Join(t.TempDir(), "daemon.addr")
					if tt.before != "" {
						publishAt(t, addrPath, tt.before)
					}
					next, err := Mark(addrPath, dlog.NewTestLogger())
					if err != nil {
						t.Fatal(err)
					}
					ctx, cancel := context.WithTimeout(context.Background(), nextBound)
					defer cancel()
					done := make(chan error, 1)

					// Act
					if when == "before the wait" {
						tt.change(t, addrPath)
						done <- next(ctx)
					} else {
						go func() { done <- next(ctx) }()
						tt.change(t, addrPath)
					}

					// Assert
					if err := <-done; err != nil {
						t.Fatalf("next = %v, want nil once daemon.addr changed", err)
					}
				})
			}
		})
	}
}

func TestMarkSleepsThroughAChangeThatIsNotTheAdvertisements(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	addrPath := filepath.Join(dir, "daemon.addr")
	publishAt(t, addrPath, "127.0.0.1:5000\npid=7\n")
	next, err := Mark(addrPath, dlog.NewTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	changes, stop := kernelevent.Follow(ctx, dlog.NewTestLogger(), dir)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- next(ctx) }()

	// Act: another file changes, as the kernel reports, and then the wait is
	// ended.
	publishAt(t, filepath.Join(dir, "other"), "x")
	if err := <-changes; err != nil {
		t.Fatal(err)
	}
	cancel()

	// Assert
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("next = %v, want its context's end: daemon.addr never changed", err)
	}
}

func TestMarkNamesAnAdvertisementItCannotRead(t *testing.T) {
	// Arrange: daemon.addr is a directory.
	addrPath := t.TempDir()

	// Act
	next, err := Mark(addrPath, dlog.NewTestLogger())

	// Assert
	if err == nil || next != nil {
		t.Fatalf("Mark = %v, want the unreadable file's error and no wait", err)
	}
}

func TestMarksWaitNamesADirectoryItCannotFollow(t *testing.T) {
	// Arrange
	next, err := Mark(filepath.Join(t.TempDir(), "gone", "daemon.addr"), dlog.NewTestLogger())
	if err != nil {
		t.Fatal(err)
	}

	// Act
	err = next(context.Background())

	// Assert
	if !errors.Is(err, kernelevent.ErrFollowFailed) {
		t.Fatalf("next = %v, want ErrFollowFailed", err)
	}
}
