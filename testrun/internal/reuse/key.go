package reuse

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"zettel/testrun/internal/confine"
)

// KeyVersion is part of every key. Changing what a key covers, or how it is
// spelled, bumps it, so no record made under the old meaning is ever reused.
const KeyVersion = "reuse-key-v7"

// Facts are the non-file inputs of a suite: everything besides the checkout
// that decides what its tests observe.
type Facts struct {
	// Suite describes the unit within its suite: its name and how it runs
	// (unitDesc).
	Suite string
	// Toolchain names each tool the suite is built and run with, with the
	// file it resolves to and its version (hostTools), and the OS and
	// architecture built for.
	Toolchain map[string]string
	// Env is every environment variable the suite's units are given, with its
	// value (Confine gives them nothing else). Run-scoped variables, whose
	// values name this run's own directories, are absent: their value is not
	// something a test can depend on, only where it puts things.
	Env map[string]string
	// Host is each host fact the unit declares (roster.HostFact) and the
	// digest of its answer.
	Host map[string]string
	// BindingBytes keys the generated protobuf code by its bytes rather than
	// its symbols (roster.Reuse.BindingBytes).
	BindingBytes bool
}

// Manifest is a key's itemized content: one digest per hashed entry
// (compacted, see compact), so two keys can be compared entry by entry to say
// WHAT changed.
type Manifest map[string]string

// Key is a suite's input key and the manifest it was computed from.
type Key struct {
	Digest   string
	Manifest Manifest
}

// Short is the key's first twelve hex digits, for a log line.
func (k Key) Short() string {
	if len(k.Digest) < 12 {
		return k.Digest
	}
	return k.Digest[:12]
}

// ComputeKey hashes facts and every entry of set under repo. A placed path
// that does not exist is an error (MissingInputError): a declared input that
// is not there is a roster that has drifted from the tree, never something to
// hash around.
func ComputeKey(repo string, set *confine.InputSet, facts Facts) (Key, error) {
	return ComputeKeyCached(repo, set, facts, KeyEnv{})
}

// ComputeKeyCached is ComputeKey reading the checkout through env's cache (nil
// reads all of it): the units of one run share most of their inputs, and
// reading each shared one once per unit cost a run most of a minute
// (HashCache).
func ComputeKeyCached(repo string, set *confine.InputSet, facts Facts, env KeyEnv) (Key, error) {
	m, err := fullManifest(repo, set, facts, env)
	if err != nil {
		return Key{}, err
	}
	return Key{Digest: m.digest(), Manifest: m.compact()}, nil
}

// fullManifest is the manifest of a key before it is digested and compacted,
// every value whole.
func fullManifest(repo string, set *confine.InputSet, facts Facts, env KeyEnv) (Manifest, error) {
	if err := set.Overlap(); err != nil {
		return nil, err
	}
	m := Manifest{}
	m["@suite"] = facts.Suite
	for name, v := range facts.Toolchain {
		m["@tool "+name] = v
	}
	for name, v := range facts.Env {
		m[envEntryPrefix+name] = v
	}
	for name, v := range facts.Host {
		m[hostEntryPrefix+name] = v
	}
	if env.Cache != nil {
		env.Cache.bind(repo, env)
	}
	if facts.BindingBytes {
		env.Bindings = nil
	}
	h := hasher{repo: repo, set: set, generated: set.Generated(), markdown: set.Markdown(), ignored: env.Ignored, bindings: env.Bindings, m: m, cache: env.Cache, use: newBindingUse()}
	for _, p := range set.Files() {
		if err := h.place(placedFile, p, hasher.file); err != nil {
			return nil, err
		}
	}
	for _, p := range set.Texts() {
		if err := h.place(placedText, p, hasher.text); err != nil {
			return nil, err
		}
	}
	for _, p := range set.Dirs() {
		if err := h.place(placedListing, p, hasher.listing); err != nil {
			return nil, err
		}
	}
	for _, p := range set.FlatDirs() {
		if err := h.place(placedFlat, p, hasher.flat); err != nil {
			return nil, err
		}
	}
	for _, p := range set.Trees() {
		if err := h.place(placedTree, p, hasher.tree); err != nil {
			return nil, err
		}
	}
	for _, p := range set.Absent() {
		if err := h.place(placedAbsent, p, hasher.absent); err != nil {
			return nil, err
		}
	}
	if err := h.addBindings(); err != nil {
		return nil, err
	}
	return m, nil
}

// compactValueLen is how many hex digits of an entry's value a stored
// manifest keeps.
const compactValueLen = 16

// compact is m with each value replaced by the first compactValueLen hex
// digits of its SHA-256: enough to tell an entry changed, a fraction of a
// directory listing's or a file line's length. The key's digest is over the
// full values; a manifest is only ever compared with another compacted one.
func (m Manifest) compact() Manifest {
	out := make(Manifest, len(m))
	for name, v := range m {
		sum := sha256.Sum256([]byte(v))
		out[name] = hex.EncodeToString(sum[:compactValueLen/2])
	}
	return out
}

// digest is the key: a hash over the manifest's sorted lines.
func (m Manifest) digest() string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	slices.Sort(names)
	sum := sha256.New()
	line := append([]byte(KeyVersion), '\n')
	sum.Write(line)
	for _, name := range names {
		// Lengths first, so no choice of names and values can collide. Each
		// line is "<len>:<name>=<len>:<value>", appended by hand: a run
		// digests millions of them.
		v := m[name]
		line = strconv.AppendInt(line[:0], int64(len(name)), 10)
		line = append(append(append(line, ':'), name...), '=')
		line = strconv.AppendInt(line, int64(len(v)), 10)
		line = append(append(append(line, ':'), v...), '\n')
		sum.Write(line)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// Changed lists the entries that differ between an earlier manifest and m,
// sorted: added, removed and altered alike.
func (m Manifest) Changed(earlier Manifest) []string {
	var out []string
	for name, v := range m {
		if old, ok := earlier[name]; !ok || old != v {
			out = append(out, name)
		}
	}
	for name := range earlier {
		if _, ok := m[name]; !ok {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

type hasher struct {
	repo string
	// set is the input set keyed. A cached part may read of it only what its
	// partKey names.
	set       *confine.InputSet
	generated []string
	// markdown are the subtrees whose documents are read as data
	// (confine.InputSet.AddMarkdown).
	markdown []string
	// ignored is what git ignores in the checkout, which a walk or a listing
	// never reads (Ignored).
	ignored Ignored
	// bindings, when set, reads the generated protobuf code by its symbols
	// (bindings.go), and use is what this key's inputs bound and named.
	bindings *Bindings
	use      *bindingUse
	m        Manifest
	cache    *HashCache
}

// cachedDigest is what a HashCache holds of one file's content, under the
// file's identity when it was read (fileIdentity). Each part says for itself
// whether it was read, since any of them may be the first asked for;
// cachedRead is the one reader and writer of them.
type cachedDigest struct {
	id string
	// digest, once read (digested), is the hash of the file's bytes.
	digest   string
	digested bool
	// named, once read (namedRead), is the bindings' symbols the file names.
	named     namedSymbols
	namedRead bool
	// code, once read (coded), is the hash of a Go file's lines that are no
	// comment (hasher.connect).
	code  string
	coded bool
	// generators, once read, is what a generated file says of its generator
	// (generatorsOf).
	generators     []string
	generatorsRead bool
}

// KeyEnv is what a key is computed with beyond its set and facts: the
// phase's cache (nil reads every file), what git ignores, and the
// generated protobuf code's symbols (nil hashes generated code by its
// bytes).
type KeyEnv struct {
	Cache    *HashCache
	Ignored  Ignored
	Bindings *Bindings
}

// fileIdentity is what a cached digest is held under.
func fileIdentity(info fs.FileInfo) string {
	id := fmt.Sprintf("%d %d %o", info.Size(), info.ModTime().UnixNano(), info.Mode())
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		id += fmt.Sprintf(" %d %d", st.Dev, st.Ino)
	}
	return id
}

// digest is the file p's content digest, through the cache when there is one.
// An entry another reading of p made (its named symbols, its generator lines)
// holds no digest yet, and is never one of an empty file.
func (h hasher) digest(p string, info fs.FileInfo) (string, error) {
	return cachedRead(h, p, info, func(c *cachedDigest) (string, bool) { return c.digest, c.digested },
		func(c *cachedDigest, v string) { c.digest, c.digested = v, true },
		func(data []byte) string {
			sum := sha256.Sum256(data)
			return hex.EncodeToString(sum[:])
		})
}

func (h hasher) abs(p string) string { return filepath.Join(h.repo, filepath.FromSlash(p)) }

// MissingInputError is a placed path the checkout does not hold. It is the
// checkout's defect, never the runner's: its roster or its imports name a
// file its tree lacks (on 2026-12-05 a branch deleted
// metaprompt-deploy-mediator.md before its roster stopped naming it). So the
// suite that declares it fails as one that cannot be planned while the rest of
// the run goes on, and a re-key after a run reads it as an input that moved
// while the suite ran.
type MissingInputError struct {
	// Path is the repository-relative path that is placed but absent.
	Path string
	// Err is the file system's own error.
	Err error
}

func (e *MissingInputError) Error() string {
	return fmt.Sprintf("reuse: input %s is declared, but the checkout does not hold it (the roster or an import names a path the tree lacks): %v", e.Path, e.Err)
}

func (e *MissingInputError) Unwrap() error { return e.Err }

func (e *MissingInputError) suiteDefect() {}

// FailsItsSuiteAlone reports whether err, met while a suite was decided, is a
// defect of what that suite declares or reads (MissingInputError,
// NoMarkdownError, HostFactError, UnreadableBindingError). Such a suite fails as
// one that will not build does, and the rest of the run goes on; any other error
// is the runner's own, and stops the run.
func FailsItsSuiteAlone(err error) bool {
	var defect interface{ suiteDefect() }
	return errors.As(err, &defect)
}

// placedErr is the error reading the placed path p failed with: a
// MissingInputError when p does not exist, else err wrapped as what (a verb
// phrase such as "input" or "list").
func placedErr(what, p string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return &MissingInputError{Path: p, Err: err}
	}
	return fmt.Errorf("reuse: %s %s: %w", what, p, err)
}

func (h hasher) file(p string) error {
	info, err := h.lstat(p)
	if err != nil {
		return placedErr("input", p, err)
	}
	return h.entry(p, info)
}

// entry hashes one placed path by its kind.
func (h hasher) entry(p string, info fs.FileInfo) error {
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(h.abs(p))
		if err != nil {
			return fmt.Errorf("reuse: read the link %s: %w", p, err)
		}
		h.m[p] = "link " + target
	case info.Mode().IsRegular() && h.bindings != nil && h.bindings.Bound(p):
		// GENERATED CODE IS READ BY ITS SYMBOLS (addBindings), never by its
		// bytes.
		h.use.bound = append(h.use.bound, p)
		if strings.HasSuffix(p, connectSuffix) {
			return h.connect(p, info)
		}
	case info.Mode().IsRegular():
		if err := h.bytes(p, info); err != nil {
			return err
		}
		return h.noteNamed(p, info)
	default:
		return fmt.Errorf("reuse: input %s is neither a regular file nor a link (%s)", p, info.Mode())
	}
	return nil
}

// beneath hashes what a placed directory holds at p. A document it leaves unread
// is keyed by its executable bit, under a name of its own: one placed by its path
// too is keyed by its contents beside it.
func (h hasher) beneath(p string, info fs.FileInfo) error {
	if info.Mode().IsRegular() && h.set.LeavesUnread(p) {
		h.m[p+unreadMark] = fmt.Sprintf("unread %o", info.Mode().Perm()&0o111)
		return nil
	}
	return h.entry(p, info)
}

// unreadMark ends the manifest entry of a document whose contents no key holds.
const unreadMark = " (unread)"

// bytes hashes the regular file p by its contents.
func (h hasher) bytes(p string, info fs.FileInfo) error {
	d, err := h.digest(p, info)
	if err != nil {
		return err
	}
	// The executable bit is part of what a test can observe.
	h.m[p] = fmt.Sprintf("file %s %o", d, info.Mode().Perm()&0o111)
	return nil
}

// connect hashes a service's generated client and handler by their code, its
// comments left out. Its symbols are its .proto's, but it states no generator
// version (generatorsOf), so nothing else would tell another generator's code
// from this one's. Whatever imports it names its service, so a unit it moves is
// one the service's own change moves already.
func (h hasher) connect(p string, info fs.FileInfo) error {
	code, err := cachedRead(h, p, info, func(c *cachedDigest) (string, bool) { return c.code, c.coded },
		func(c *cachedDigest, v string) { c.code, c.coded = v, true },
		func(data []byte) string {
			sum := sha256.New()
			for line := range bytes.Lines(data) {
				if !lineComment.Match(line) {
					sum.Write(line)
				}
			}
			return hex.EncodeToString(sum.Sum(nil))
		})
	if err != nil {
		return err
	}
	h.m[p] = "code " + code
	return nil
}

// lineComment is a whole-line Go comment. A directive (//go:build) has no space
// after its slashes, and is code.
var lineComment = regexp.MustCompile(`^\s*//(\s|$)`)

// absent keys whether anything is at a path the unit may see is missing. What
// appears there, though no unit may read it, changes what the unit sees, from a
// missing file to a refused one: the key moves with it, before a pass is
// reused and before one is recorded.
func (h hasher) absent(p string) error {
	there, err := lookFor(h.repo, p)
	if err != nil {
		return err
	}
	if there {
		h.m[p+" (known to be absent)"] = "appeared"
		return nil
	}
	h.m[p+" (known to be absent)"] = "absent"
	return nil
}

// text hashes a file the suite reads as text (confine.InputSet.AddText): by its
// bytes, generated or not, and naming no symbol, since it is data to the
// suite and no code of its own.
func (h hasher) text(p string) error {
	info, err := h.lstat(p)
	if err != nil {
		return placedErr("input", p, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("reuse: input %s, read as text, is no regular file (%s)", p, info.Mode())
	}
	return h.bytes(p, info)
}

// listing hashes the names in directory p, each with its kind.
//
// A GENERATED ENTRY IS NOT LISTED: the run itself creates and deletes those
// trees (an install, a build, a tool's cache), so whether one exists says
// nothing about the suite's inputs, and listing it would move the key the
// moment a run first creates it. Nor is vite's transient bundle of a config
// (isConfigBundle), for the same reason.
func (h hasher) listing(p string) error {
	entries, err := h.readDir(p)
	if err != nil {
		return placedErr("list", p, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if h.skipped(path.Join(p, e.Name())) || confine.IsConfigBundle(e.Name()) {
			continue
		}
		kind := "f"
		switch {
		case e.Type()&fs.ModeSymlink != 0:
			kind = "l"
		case e.IsDir():
			kind = "d"
		}
		names = append(names, kind+":"+e.Name())
	}
	sort.Strings(names)
	h.m[p+"/"] = "dir " + strings.Join(names, " ")
	return nil
}

// skipped reports whether a walk or a listing leaves the repository-relative
// path rel out: it lies in one of the set's generated subtrees, or git
// ignores it.
func (h hasher) skipped(rel string) bool {
	return h.isGenerated(rel) || h.ignored.Has(rel)
}

// isGenerated reports whether the repository-relative path rel lies in one of
// the set's generated subtrees.
func (h hasher) isGenerated(rel string) bool {
	for _, g := range h.generated {
		if confine.Under(rel, g) {
			return true
		}
	}
	return false
}

// flat hashes a directory's listing and every non-directory entry in it.
func (h hasher) flat(p string) error {
	if err := h.listing(p); err != nil {
		return err
	}
	entries, err := h.readDir(p)
	if err != nil {
		return fmt.Errorf("reuse: list %s: %w", p, err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := h.lstat(p + "/" + e.Name())
		if err != nil {
			return fmt.Errorf("reuse: stat %s/%s: %w", p, e.Name(), err)
		}
		if err := h.beneath(p+"/"+e.Name(), info); err != nil {
			return err
		}
	}
	return nil
}

// tree hashes every entry beneath p, skipping the generated subtrees in it.
func (h hasher) tree(p string) error {
	info, err := h.lstat(p)
	if err != nil {
		return placedErr("input tree", p, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("reuse: input tree %s is not a directory", p)
	}
	if h.skipped(p) {
		return nil
	}
	return h.walk(p)
}

// walk hashes directory p's listing and every entry beneath it that is not
// skipped.
func (h hasher) walk(p string) error {
	if err := h.listing(p); err != nil {
		return err
	}
	entries, err := h.readDir(p)
	if err != nil {
		return fmt.Errorf("reuse: walk %s: %w", h.abs(p), err)
	}
	for _, e := range entries {
		rel := path.Join(p, e.Name())
		if h.skipped(rel) {
			continue
		}
		if e.IsDir() {
			if err := h.walk(rel); err != nil {
				return err
			}
			continue
		}
		info, err := h.lstat(rel)
		if err != nil {
			return fmt.Errorf("reuse: stat %s: %w", rel, err)
		}
		if err := h.beneath(rel, info); err != nil {
			return err
		}
	}
	return nil
}
