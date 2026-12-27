package harness

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLayInCheckoutPutsEveryArtifactWhereTheLayoutNamesIt(t *testing.T) {
	// Arrange
	checkout := t.TempDir()
	binary := filepath.Join(t.TempDir(), "zettel")
	writeFile(t, binary, "the daemon\n")

	// Act
	in := layInCheckout(t, checkout, binary)

	// Assert
	tests := []struct{ name, got, rel string }{
		{name: "daemon", got: in.Binary, rel: "src/daemon/bin/zettel"},
		{name: "shim", got: in.ShimMain, rel: "src/shim/claude/dist/main.js"},
		{name: "webapp", got: in.WebappDist, rel: "src/webapp/dist"},
		{name: "prompts", got: in.Prompts, rel: "harness/prompts"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if want := filepath.Join(checkout, filepath.FromSlash(tt.rel)); tt.got != want {
				t.Fatalf("place = %q, want %q", tt.got, want)
			}
			if _, err := os.Stat(tt.got); err != nil {
				t.Fatalf("nothing stands there: %v", err)
			}
		})
	}
	if target, err := os.Readlink(in.Binary); err != nil || target != binary {
		t.Fatalf("daemon link = %q, %v; want a link to %q", target, err, binary)
	}
}
