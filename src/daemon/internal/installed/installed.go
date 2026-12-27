// Package installed holds where this daemon's built artifacts (its own binary,
// the shim bundle and the webapp dist) are installed, which is not always where
// the checkout's layout names them: between a landing that moves them and the
// end of the deploy that carries it, they still stand where the last deploy put
// them. The daemon serves and spawns from here, and a deploy moves it once the
// new builds stand at the layout's locations.
package installed

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"zettel/shared/atomicfile"
	"zettel/shared/layout"
)

// shimModuleMarker is the package.json written beside an installed shim bundle.
// Node takes a .js file's module kind from the nearest package.json above it,
// and a landing that moves the shim's sources takes theirs away from above the
// bundle still installed in the old place.
const shimModuleMarker = "package.json"

const shimModuleBody = `{"type":"module"}` + "\n"

// Places are the installed artifacts' places. Safe for concurrent use.
type Places struct {
	root string
	// pinned are the places a flag named outright (--shim-main,
	// --webapp-dist), which nothing moves; an empty field follows the record.
	pinned layout.Places

	mu sync.RWMutex
	at layout.Places
}

// Open reads where the checkout at root has its artifacts installed.
func Open(root string, pinned layout.Places) (*Places, error) {
	at, err := layout.Installed(root)
	if err != nil {
		return nil, fmt.Errorf("installed: %w", err)
	}
	return &Places{root: root, pinned: pinned, at: at}, nil
}

// Daemon is the installed daemon binary.
func (p *Places) Daemon() string { return p.current().Daemon }

// Shim is the installed shim bundle.
func (p *Places) Shim() string { return p.current().Shim }

// Webapp is the installed webapp dist.
func (p *Places) Webapp() string { return p.current().Webapp }

// Targets are where the checkout's layout says, as it stands now, a deploy is
// to install the artifacts.
func (p *Places) Targets() (layout.Places, error) {
	targets, err := layout.Targets(p.root)
	if err != nil {
		return layout.Places{}, fmt.Errorf("installed: %w", err)
	}
	return overlay(targets, p.pinned), nil
}

// Boot settles the record at a daemon's start. With no record yet, and this
// daemon's binary exe standing where the layout names it, the layout's places
// are written down, so a later landing that renames them cannot lose where
// the artifacts stand. The installed shim bundle gets its module marker.
func (p *Places) Boot(exe string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := os.Stat(filepath.Join(p.root, filepath.FromSlash(layout.InstalledFile)))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if sameFile(exe, p.at.Daemon) {
			if err := layout.WriteInstalled(p.root, p.at); err != nil {
				return fmt.Errorf("installed: %w", err)
			}
		}
	case err != nil:
		return fmt.Errorf("installed: read the record: %w", err)
	}
	return p.markShimLocked()
}

// MoveTo records that the artifacts now stand at to, and serves and spawns
// from there. It answers the undo a rollback runs.
func (p *Places) MoveTo(to layout.Places) (func() error, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	before := p.at
	next := overlayUnpinned(before, to, p.pinned)
	if next == before {
		return func() error { return nil }, nil
	}
	if err := p.recordLocked(next); err != nil {
		return nil, err
	}
	return func() error {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.recordLocked(before)
	}, nil
}

func (p *Places) recordLocked(at layout.Places) error {
	if err := layout.WriteInstalled(p.root, at); err != nil {
		return fmt.Errorf("installed: %w", err)
	}
	p.at = at
	return p.markShimLocked()
}

// markShimLocked writes the module marker beside the installed shim bundle,
// where a bundle stands and carries none. A shim a flag named is not the
// checkout's build and is left alone.
func (p *Places) markShimLocked() error {
	if p.pinned.Shim != "" {
		return nil
	}
	if _, err := os.Stat(p.at.Shim); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("installed: stat the shim bundle: %w", err)
	}
	marker := filepath.Join(filepath.Dir(p.at.Shim), shimModuleMarker)
	if _, err := os.Stat(marker); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("installed: stat %s: %w", marker, err)
	}
	if err := atomicfile.Replace(marker, []byte(shimModuleBody), atomicfile.Options{Mode: 0o644}); err != nil {
		return fmt.Errorf("installed: mark the shim bundle's module kind: %w", err)
	}
	return nil
}

func (p *Places) current() layout.Places {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return overlay(p.at, p.pinned)
}

// overlay is base with every pinned field over it.
func overlay(base, pinned layout.Places) layout.Places {
	for _, one := range []struct{ into, from *string }{
		{&base.Daemon, &pinned.Daemon}, {&base.Shim, &pinned.Shim}, {&base.Webapp, &pinned.Webapp},
	} {
		if *one.from != "" {
			*one.into = *one.from
		}
	}
	return base
}

// overlayUnpinned is to, keeping before's value of every pinned field: a
// pinned place is not the checkout's to record.
func overlayUnpinned(before, to, pinned layout.Places) layout.Places {
	if pinned.Daemon != "" {
		to.Daemon = before.Daemon
	}
	if pinned.Shim != "" {
		to.Shim = before.Shim
	}
	if pinned.Webapp != "" {
		to.Webapp = before.Webapp
	}
	return to
}

// sameFile reports whether two paths name one file, through any symlinks.
func sameFile(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// SpawnBinary answers the daemon binary to spawn a successor from. A daemon
// running the installed binary (self) spawns whatever is installed at the time
// of the spawn, which a deploy may have moved; one running any other binary (a
// test's, a hand build) spawns itself.
func (p *Places) SpawnBinary(self string) func() string {
	if !sameFile(self, p.Daemon()) {
		return func() string { return self }
	}
	return p.Daemon
}
