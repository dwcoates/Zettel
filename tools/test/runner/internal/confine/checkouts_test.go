package confine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCheckouts(t *testing.T) {
	// Arrange: a checkout, a second one listed by a symlink to it, a
	// directory git lists that is gone, and one that no path can resolve.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main, linked, link, loop := filepath.Join(dir, "main"), filepath.Join(dir, "linked"), filepath.Join(dir, "link"), filepath.Join(dir, "loop")
	for _, d := range []string{main, linked} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, l := range [][2]string{{linked, link}, {loop, loop}} {
		if err := os.Symlink(l[0], l[1]); err != nil {
			t.Fatal(err)
		}
	}
	list := func(paths ...string) []byte {
		var b strings.Builder
		for _, p := range paths {
			b.WriteString("worktree " + p + "\nHEAD c0ffee\nbranch refs/heads/x\n\n")
		}
		return []byte(b.String())
	}
	tests := []struct {
		name    string
		listed  []byte
		want    []string
		wantErr string
	}{
		{name: "every checkout listed, resolved", listed: list(main, link), want: []string{main, linked}},
		{name: "one whose directory is gone denies nothing", listed: list(main, filepath.Join(dir, "gone")), want: []string{main}},
		{name: "one that cannot be resolved fails", listed: list(main, loop), wantErr: "resolve the checkout " + loop},
		{name: "a listing without the checkout itself fails", listed: list(linked), wantErr: "does not name the checkout " + main},
		{name: "an empty listing fails", wantErr: "does not name the checkout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := Checkouts(main, tt.listed)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("Checkouts = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}
