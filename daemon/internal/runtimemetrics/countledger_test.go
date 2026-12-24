package runtimemetrics

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"
)

func TestAdvanceMark(t *testing.T) {
	kind := shimv1.ShimLatencyKind_SHIM_LATENCY_KIND_FIRST_OUTPUT
	tests := []struct {
		name                      string
		mark, frame, next, growth *shimv1.ShimMeasurements
	}{
		{
			name: "an unmarked run is all growth",
			mark: &shimv1.ShimMeasurements{}, frame: kindFrame(kind, 2),
			next: kindFrame(kind, 2), growth: kindFrame(kind, 2),
		},
		{
			name: "figures past the mark grow by the difference",
			mark: kindFrame(kind, 2), frame: kindFrame(kind, 5),
			next: kindFrame(kind, 5), growth: kindFrame(kind, 3),
		},
		{
			name: "figures behind the mark add nothing and keep it",
			mark: kindFrame(kind, 5), frame: kindFrame(kind, 2),
			next: kindFrame(kind, 5), growth: kindFrame(kind, 0),
		},
		{
			name: "a figure the frame leaves out keeps its mark",
			mark: kindFrame(kind, 5), frame: &shimv1.ShimMeasurements{CountedSinceUnixMs: 100},
			next: kindFrame(kind, 5), growth: &shimv1.ShimMeasurements{CountedSinceUnixMs: 100},
		},
		{
			name:   "spend grows per tag",
			mark:   spendFrame(100, "", warmEntry(2, 1000, 50)),
			frame:  spendFrame(100, "/home", warmEntry(3, 1500, 50)),
			next:   spendFrame(100, "", warmEntry(3, 1500, 50)),
			growth: spendFrame(100, "/home", warmEntry(1, 500, 0)),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			next, growth := advanceMark(tt.mark, tt.frame)

			// Assert
			if !proto.Equal(next, tt.next) {
				t.Fatalf("next = %v, want %v", next, tt.next)
			}
			if !proto.Equal(growth, tt.growth) {
				t.Fatalf("growth = %v, want %v", growth, tt.growth)
			}
		})
	}
}

func TestEachTokenKindPairsEveryKindWithItsOwn(t *testing.T) {
	// Arrange
	was := &conversationv1.VendorTokens{UncachedInput: 1, CacheRead: 2, CacheWrite_5M: 3, CacheWrite_1H: 4, Output: 5}
	now := &conversationv1.VendorTokens{UncachedInput: 10, CacheRead: 20, CacheWrite_5M: 30, CacheWrite_1H: 40, Output: 50}

	// Act
	got := eachTokenKind(was, now, grew[uint64])

	// Assert
	want := &conversationv1.VendorTokens{UncachedInput: 9, CacheRead: 18, CacheWrite_5M: 27, CacheWrite_1H: 36, Output: 45}
	if !proto.Equal(got, want) {
		t.Fatalf("eachTokenKind = %v, want %v", got, want)
	}
}

func TestOpeningTheLedgerDropsOnlyMarksPastTheRetention(t *testing.T) {
	// Arrange
	root := t.TempDir()
	dir := filepath.Join(root, countLedgerDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	now := time.Now()
	files := map[string]time.Duration{
		"ws1.100" + markSuffix: countRetention + time.Hour,
		"ws1.200" + markSuffix: countRetention - time.Hour,
		"ws1" + lockSuffix:     countRetention + time.Hour,
	}
	for name, age := range files {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		if err := os.Chtimes(path, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatalf("age %s: %v", name, err)
		}
	}

	// Act
	_, stale, err := openCountLedger(root, now)

	// Assert
	if err != nil || stale != nil {
		t.Fatalf("open = %v, %v", stale, err)
	}
	for name, kept := range map[string]bool{"ws1.100" + markSuffix: false, "ws1.200" + markSuffix: true, "ws1" + lockSuffix: true} {
		_, err := os.Stat(filepath.Join(dir, name))
		if got := !errors.Is(err, fs.ErrNotExist); got != kept {
			t.Fatalf("%s kept = %v, want %v", name, got, kept)
		}
	}
}

func TestOpeningTheLedgerUnderAFileFails(t *testing.T) {
	// Arrange
	root := filepath.Join(t.TempDir(), "root")
	if err := os.WriteFile(root, nil, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	// Act
	_, _, err := openCountLedger(root, time.Now())

	// Assert
	if err == nil {
		t.Fatal("open under a file succeeded")
	}
}
