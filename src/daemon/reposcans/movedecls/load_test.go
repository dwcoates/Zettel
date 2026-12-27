package main

import (
	"slices"
	"testing"
)

// TestListArguments holds both builds to the flags the test runs and the deploys
// compile with, so neither compiles a copy of the daemon of its own.
func TestListArguments(t *testing.T) {
	tests := []struct {
		name        string
		planned     bool
		wantOverlay bool
	}{
		{name: "the tree on disk"},
		{name: "the tree the moves would leave", planned: true, wantOverlay: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := listArguments(tt.planned, "overlay.json")

			// Assert
			for _, shared := range []string{"-trimpath", "-gcflags=all=-dwarf=false"} {
				if !slices.Contains(got, shared) {
					t.Errorf("the arguments %q lack %s", got, shared)
				}
			}
			if slices.Contains(got, "-overlay=overlay.json") != tt.wantOverlay {
				t.Errorf("the arguments %q name the overlay: want %v", got, tt.wantOverlay)
			}
			if got[0] != "list" || got[len(got)-1] != "./..." {
				t.Errorf("the arguments %q do not list every package", got)
			}
		})
	}
}
