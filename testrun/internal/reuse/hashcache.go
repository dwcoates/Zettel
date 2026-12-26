package reuse

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"sync"

	"zettel/testrun/internal/confine"
)

// HashCache is what one phase of a run has read of the checkout: each path's
// lstat, each directory's entries, each file's digest, and each placement's
// whole part of a key (keyPart), so the units of a run, which share most of
// their inputs, share the reads.
//
// ONE CACHE LIVES FOR ONE PHASE: the decision's keys, or the re-keys after
// the run, never both. A cache answers from its first read, so what changes
// in the checkout while its phase lasts is not seen by it; the re-key starts
// from an empty one after the units ended, and so reads every input afresh:
// an edited file, an added one and a changed mode each move it, and the unit
// records nothing. A cache is also of one checkout read one way (bind).
//
// A FAILED READ IS NEVER AN ANSWER: it is returned to whoever asked and
// forgotten, so the next to ask reads again. It is safe for concurrent use.
type HashCache struct {
	infos *memo[string, fs.FileInfo]
	dirs  *memo[string, []fs.DirEntry]
	parts *memo[partKey, keyPart]

	mu sync.Mutex
	// m holds each file's digest, and what else is read from its content.
	m map[string]cachedDigest
	// bound, once set, is the checkout and the environment every key computed
	// through this cache shares.
	bound    bool
	repo     string
	ignored  Ignored
	bindings *Bindings
}

// NewHashCache is an empty cache.
func NewHashCache() *HashCache {
	return &HashCache{
		infos: newMemo[string, fs.FileInfo](),
		dirs:  newMemo[string, []fs.DirEntry](),
		parts: newMemo[partKey, keyPart](),
		m:     map[string]cachedDigest{},
	}
}

// bind holds the cache to the first checkout, ignored list and bindings it is
// used with. A key part depends on all three, so a cache used with others
// would answer for another checkout or another phase: a caller's bug.
func (c *HashCache) bind(repo string, env KeyEnv) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.bound {
		c.bound, c.repo, c.ignored, c.bindings = true, repo, slices.Clone(env.Ignored), env.Bindings
		return
	}
	if c.repo != repo || c.bindings != env.Bindings || !slices.Equal(c.ignored, env.Ignored) {
		panic(fmt.Sprintf("reuse: a hash cache of %s was used for %s, or with another ignored list or other bindings: one cache lives for one phase", c.repo, repo))
	}
}

// ignoring is a cache of c's reads of the checkout, for keys over another
// ignored list. It holds no key part, since what git ignores decides each.
func (c *HashCache) ignoring() *HashCache {
	c.mu.Lock()
	defer c.mu.Unlock()
	return &HashCache{infos: c.infos, dirs: c.dirs, parts: newMemo[partKey, keyPart](), m: maps.Clone(c.m)}
}

// appeared is what c's listings hold that before's did not, sorted, a
// directory ending in "/": top in the directories before had listed, and below
// in the ones it had not, which are mostly the new ones themselves. A nil
// before had listed nothing.
func (c *HashCache) appeared(before *HashCache) (top, below []string) {
	listed := map[string]map[string]bool{}
	if before != nil {
		before.dirs.each(func(dir string, entries []fs.DirEntry) {
			names := make(map[string]bool, len(entries))
			for _, e := range entries {
				names[e.Name()] = true
			}
			listed[dir] = names
		})
	}
	c.dirs.each(func(dir string, entries []fs.DirEntry) {
		names, known := listed[dir]
		for _, e := range entries {
			if names[e.Name()] {
				continue
			}
			p := path.Join(dir, e.Name())
			if e.IsDir() {
				p += "/"
			}
			if known {
				top = append(top, p)
			} else {
				below = append(below, p)
			}
		}
	})
	slices.Sort(top)
	slices.Sort(below)
	return top, below
}

// placement is how an input set places a path, which decides what of the
// path a key holds.
type placement string

const (
	placedFile    placement = "file"
	placedText    placement = "text"
	placedListing placement = "listing"
	placedFlat    placement = "flat"
	placedTree    placement = "tree"
	placedAbsent  placement = "absent"
)

// partKey names one keyPart: the placement, its path, and the set's generated
// subtrees that bear on the path (generatedAt) and the suffixes its subtrees
// leave unread, all that a set decides of what is hashed beyond the placement.
// byBytes is set when the unit's
// generated code is keyed by its bytes though the phase has bindings
// (Facts.BindingBytes).
type partKey struct {
	placement placement
	path      string
	generated string
	unread    string
	byBytes   bool
}

// keyPart is what one placement adds to a key: its manifest entries, and what
// its files did with the generated code. A cached part is shared, and never
// changed once made.
type keyPart struct {
	m   Manifest
	use *bindingUse
}

// place adds the part of the key that placing the path p as pl makes, which
// hash computes. Through a cache the part is computed once per phase and
// shared by every set that places p the same way.
func (h hasher) place(pl placement, p string, hash func(h hasher, p string) error) error {
	if h.cache == nil {
		return hash(h, p)
	}
	part, err := h.cache.parts.get(partKey{placement: pl, path: p, generated: h.generatedAt(p), unread: strings.Join(h.unread, "/"), byBytes: h.bindings == nil}, func() (keyPart, error) {
		own := h
		own.m, own.use = Manifest{}, newBindingUse()
		if err := hash(own, p); err != nil {
			return keyPart{}, err
		}
		return keyPart{m: own.m, use: own.use}, nil
	})
	if err != nil {
		return err
	}
	for name, v := range part.m {
		h.m[name] = v
	}
	h.use.bound = append(h.use.bound, part.use.bound...)
	for i := range part.use.named {
		h.use.named[i] = true
	}
	h.use.global = h.use.global || part.use.global
	return nil
}

// newBindingUse is a use of no generated code.
func newBindingUse() *bindingUse { return &bindingUse{named: map[int]bool{}} }

// generatedAt spells the set's generated subtrees that lie in p or hold it:
// the ones a listing or a walk of p can meet.
func (h hasher) generatedAt(p string) string {
	var at []string
	for _, g := range h.generated {
		if confine.Under(g, p) || confine.Under(p, g) {
			at = append(at, g)
		}
	}
	return strings.Join(at, "\x00")
}

// lstat is the path p's own lstat, through the cache when there is one.
func (h hasher) lstat(p string) (fs.FileInfo, error) {
	read := func() (fs.FileInfo, error) { return os.Lstat(h.abs(p)) }
	if h.cache == nil {
		return read()
	}
	return h.cache.infos.get(p, read)
}

// readDir is directory p's entries, sorted by name, through the cache when
// there is one.
func (h hasher) readDir(p string) ([]fs.DirEntry, error) {
	read := func() ([]fs.DirEntry, error) { return os.ReadDir(h.abs(p)) }
	if h.cache == nil {
		return read()
	}
	return h.cache.dirs.get(p, read)
}
