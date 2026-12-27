package harness

import (
	"os"
	"path/filepath"
	"testing"

	"zettel/shared/layout/layouttest"
)

// inCheckout are the places of a daemon that runs the way an install does: its
// binary, shim bundle, webapp dist and prompts stand in its own checkout where
// the checkout's layout names them, and no flag says where they are.
type inCheckout struct {
	Binary, ShimMain, WebappDist, Prompts string
}

// layInCheckout lays binary, a placeholder shim bundle, a fake webapp dist and
// the prompts into checkout at the standard layout's places. The daemon binary
// is a symbolic link: a hard link moves the shared binary's change time
// (installServices), and a deploy renames over the link, never through it.
func layInCheckout(t testing.TB, checkout, binary string) inCheckout {
	t.Helper()
	entries := layouttest.Standard()
	at := func(rel string) string { return filepath.Join(checkout, filepath.FromSlash(rel)) }
	in := inCheckout{
		Binary:     at(entries.Artifacts["daemon"]),
		ShimMain:   at(entries.Artifacts["shim"]),
		WebappDist: at(entries.Artifacts["webapp"]),
		Prompts:    at(entries.Sources["prompts"]),
	}
	for _, file := range []string{in.Binary, in.ShimMain} {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatalf("harness: mkdir %s: %v", filepath.Dir(file), err)
		}
	}
	if err := os.Symlink(binary, in.Binary); err != nil {
		t.Fatalf("harness: link the daemon binary into the checkout: %v", err)
	}
	writeFile(t, in.ShimMain, "// placeholder shim module\n")
	NewFakeWebappDist(t, in.WebappDist)
	LinkPrompts(t, in.Prompts)
	return in
}
