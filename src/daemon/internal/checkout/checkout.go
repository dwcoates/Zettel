// Package checkout resolves the Zettel checkout the daemon binary was
// deployed from. Where anything stands inside it is the layout file's to say
// (zettel/shared/layout).
package checkout

import (
	"fmt"
	"os"
	"path/filepath"

	"zettel/shared/layout"
)

// Env is the environment override for the checkout root.
const Env = "ZETTEL_CHECKOUT"

// Root resolves the checkout root: $ZETTEL_CHECKOUT when set, otherwise
// the nearest ancestor of exePath that holds the layout file (layout.File). The
// answer is the repository root.
//
// When the environment variable is set, it is used verbatim (cleaned with
// filepath.Clean) and is not validated against the marker, because an
// operator naming a root means it.
//
// Absent the environment variable, exePath's symlinks are resolved first (a
// failure to resolve them falls back to the given path rather than failing),
// and the search walks upward from the executable's directory; the first
// ancestor that holds the layout file wins.
//
// If neither the environment variable nor the walk yields a root, Root
// returns a loud error naming exePath and Env rather than a guessed or
// relative path.
func Root(exePath string) (string, error) {
	return resolveRoot(exePath, builtFrom)
}

// builtFrom is the repository root this binary was built from, stamped at link
// time (BuiltFromLink) by tools/build/build-frontend.sh. It is empty in a binary
// nobody stamped (a test harness's or a hand-run `go build`), which then
// resolves through the environment or its own location, or is refused.
//
// A STAMP, NOT THE COMPILED-IN SOURCE PATH. Every Go build here runs with
// -trimpath, so worktrees share one build cache instead of each caching its
// own copy of every package; -trimpath removes the absolute source paths
// runtime.Caller would have answered, so the checkout is named explicitly.
var builtFrom string

// BuiltFromLink is the -ldflags -X binding that stamps root as the module
// root a binary was built from.
func BuiltFromLink(root string) string {
	return builtFromSymbol + "=" + root
}

// builtFromSymbol is builtFrom's linker name.
const builtFromSymbol = "zettel/daemon/internal/checkout.builtFrom"

// resolveRoot is Root with its LAST RESORT injected. The stamp is the one
// input the process cannot change, so the refusal that follows a walk finding
// nothing is unreachable without a seam here; production passes builtFrom and
// behaves exactly as Root's documentation says.
func resolveRoot(exePath, stamp string) (string, error) {
	if env, ok := os.LookupEnv(Env); ok {
		return filepath.Clean(env), nil
	}

	resolved, err := filepath.EvalSymlinks(exePath)
	if err != nil {
		resolved = exePath
	}

	dir := filepath.Dir(resolved)
	for {
		if layout.Holds(dir) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}

	// THE BINARY WAS NOT DEPLOYED INTO THE CHECKOUT. A staged deploy build
	// lands outside the tree, so the repository root stamped into it at build
	// time names the tree it was built from: the same tree a deployed binary
	// would have been copied out of.
	if stamp == "" {
		return "", fmt.Errorf(
			"resolve Zettel checkout: no ancestor of %q contains %q, and the binary carries no %s stamp; set %s to override",
			exePath, layout.File, builtFromSymbol, Env)
	}
	root := filepath.Clean(stamp)
	// A checkout that moved after the binary was built leaves a stamp that no
	// longer exists.
	info, err := os.Stat(root)
	if err != nil {
		return "", fmt.Errorf(
			"resolve Zettel checkout: no ancestor of %q contains %q, and the stamped root is unusable: %w; set %s to override",
			exePath, layout.File, err, Env)
	}
	if !info.IsDir() {
		return "", fmt.Errorf(
			"resolve Zettel checkout: no ancestor of %q contains %q, and the stamped root %q is not a directory; set %s to override",
			exePath, layout.File, stamp, Env)
	}
	if !layout.Holds(root) {
		return "", fmt.Errorf(
			"resolve Zettel checkout: no ancestor of %q contains %q, and the stamped root %q does not hold it either; set %s to override",
			exePath, layout.File, stamp, Env)
	}
	return root, nil
}
