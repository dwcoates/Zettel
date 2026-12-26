package discover

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"zettel/shim-claude-sidecar/internal/disk"
	"zettel/shim-claude-sidecar/internal/filestamp"
	"zettel/shim-claude-sidecar/internal/logging"
)

// A FULL SCAN COSTS WHAT CHANGED, NOT WHAT EXISTS.
//
// OPTIMIZATION (2026-12-24). Scan used to glob the whole tree and resolve
// every match's symlinks on every rescan: 8,500 targets, 0.45-0.69s of CPU and
// 1.2-5.5s of wall every 30 seconds, on the loop that also reads transcripts,
// and up to 43MB read back from the disk because the host's vnode table is
// full and a stat of a file nobody holds has to be read again. So Scan keeps
// each directory's listing with the stamp the directory had just before it was
// listed, and a pass stats each directory and lists only the ones whose stamp
// moved. A file in a directory that did not move costs nothing.
//
// SCAN IS STILL THE AUTHORITY: it answers every target on every pass, exactly
// the ones the globs would find. Adding, removing or renaming an entry moves
// its directory's stamp, and a listing taken in the same clock tick as such a
// change is never trusted (filestamp.SettledBy). What a directory's stamp does
// not show is asked again on every pass: a symlink is resolved (it may gain,
// lose or change its target), and a transcript's meta file is stat'ed
// (withMeta).
//
// A DIRECTORY THAT CANNOT BE READ IS NOT AN EMPTY ONE. It keeps the targets of
// its last listing, its failure is stated once per condition, and it is listed
// again on the next pass. Reading it as empty would have the caller forget
// every file under it.

// shape is which of the shapes a file has. Targets are answered in shape order
// within a root, then in path order, as the globs answered them.
type shape int

const (
	shapeNone shape = iota - 1
	shapeSession
	shapeSubagent
	shapeJournal
	shapeWorkflowAgent
	shapeCount
)

// shapeSpool is a spool tree's one shape, the first of its own order.
const shapeSpool = shapeSession

// level is one level of the tree: which of a directory's entries are files of
// a shape, and which are directories to go into.
type level struct {
	// file answers the shape a file of this name has here, or shapeNone. Nil
	// for a level that holds none.
	file func(name string) shape
	// below answers the level of the directory of this name, or nil for one
	// nothing discoverable is under. Nil for a level that holds none.
	below func(name string) *level
	// namesOnly lists the directory without asking what any entry is.
	namesOnly bool
}

// The levels below a config root's projects directory:
// <project>/<session>/subagents/workflows/wf_<id>.
var (
	projectsLevel = &level{below: always(projectLevel)}
	projectLevel  = &level{
		file: func(name string) shape {
			if strings.HasSuffix(name, ".jsonl") {
				return shapeSession
			}
			return shapeNone
		},
		below: always(sessionLevel),
	}
	sessionLevel   = &level{below: only("subagents", subagentsLevel)}
	subagentsLevel = &level{
		file: func(name string) shape {
			if isAgentTranscript(name) {
				return shapeSubagent
			}
			return shapeNone
		},
		below: only("workflows", workflowsLevel),
	}
	workflowsLevel = &level{below: func(name string) *level {
		if strings.HasPrefix(name, "wf_") {
			return workflowLevel
		}
		return nil
	}}
	workflowLevel = &level{file: func(name string) shape {
		switch {
		case name == "journal.jsonl":
			return shapeJournal
		case isAgentTranscript(name):
			return shapeWorkflowAgent
		}
		return shapeNone
	}}
)

// The levels below a spool uid dir: <cwd-slug>/<vendor session>/tasks.
var (
	uidLevel          = &level{below: always(slugLevel)}
	slugLevel         = &level{below: always(spoolSessionLevel)}
	spoolSessionLevel = &level{below: only("tasks", tasksLevel)}
	tasksLevel        = &level{file: func(name string) shape {
		if strings.HasSuffix(name, ".output") {
			return shapeSpool
		}
		return shapeNone
	}}
)

// always goes into every directory; only goes into the one named.
func always(next *level) func(string) *level { return func(string) *level { return next } }
func only(wanted string, next *level) func(string) *level {
	return func(name string) *level {
		if name == wanted {
			return next
		}
		return nil
	}
}

// uidDirPrefix begins the name of every uid dir the vendor makes in the system
// temp dir.
const uidDirPrefix = "claude-"

// spoolRootLevel is the level of the spool root whose entries are NAMES,
// choosing ONE of the root's two spellings.
//
// ROOT IS THE UID DIR'S PARENT when it holds a claude-* entry, and always when
// it is the system temp dir (production's /tmp is never itself a uid dir, even
// before the vendor has made one); then only its claude-* entries are gone
// into. Otherwise root IS the uid dir (a mock harness points the flag straight
// at the directory its vendor writes into, whatever it is named).
//
// THE PARENT'S OTHER ENTRIES ARE NEVER READ. Listing the children of every
// directory in /tmp reached a RAM disk's mount point whose disk manager had
// wedged, and the listing blocked in an uninterruptible wait: the sidecar
// answered no signal, and every launchd stop of it waited out the 20s
// ExitTimeOut (2026-10-12, 29s of a boot's startup). So the root is listed by
// name alone, and no entry of it but a uid dir is stat'ed or opened.
func spoolRootLevel(root string, names []string) *level {
	parent := isSystemTemp(root)
	for _, name := range names {
		parent = parent || strings.HasPrefix(name, uidDirPrefix)
	}
	if !parent {
		return uidLevel
	}
	return uidParentLevel
}

var uidParentLevel = &level{below: func(name string) *level {
	if strings.HasPrefix(name, uidDirPrefix) {
		return uidLevel
	}
	return nil
}}

// isSystemTemp reports whether root is the system temp dir, which holds every
// process's scratch and is never a vendor uid dir.
func isSystemTemp(root string) bool {
	clean := filepath.Clean(root)
	return clean == "/tmp" || clean == "/private/tmp"
}

// dirNode is one directory of the tree and its last listing.
type dirNode struct {
	name string
	// level is what the directory's entries mean. Nil for the spool root,
	// whose level is chosen from its names at every listing (spoolRootLevel).
	level *level
	// link says the entry may be a symlink, so its path is resolved on every
	// pass. An entry the listing says is not one needs no resolving: its
	// parent's path is resolved already.
	link bool
	// path is the directory's resolved path, empty until it is known.
	path string

	// stamp is the directory's stamp from just before its last listing, and
	// trusted says the listing stands while it does not move.
	stamp   filestamp.Stamp
	trusted bool
	dirs    []*dirNode
	files   []*fileNode
}

// fileNode is one file of a shape.
type fileNode struct {
	name  string
	shape shape
	link  bool
	// path is the file's resolved path, empty until it is classified, and
	// target and ok are its classification without its meta.
	path   string
	target Target
	ok     bool
	// answered is the target with its meta, as the last pass that could read
	// the directory answered it. Nil for a file that needs no meta.
	answered *Target
}

// found is one file a walk reached. remembered says its directory could not be
// read, so the file is answered as it last was.
type found struct {
	file       *fileNode
	remembered bool
}

// walk is one pass over one tree.
type walk struct {
	d *Discoverer
	// look is the instant before the pass's first stat.
	look time.Time
	// register makes the directories holding a file of this resolved path
	// candidates the kernel is asked to report (change.go).
	register func(path string)
	found    [shapeCount][]found
}

// enter walks one tree from its root, whose own path may run through a
// symlink and so is resolved on every pass.
func (w *walk) enter(root *dirNode, path string) {
	if resolved := w.follow(path, root.path); resolved != root.path {
		root.become(resolved)
	}
	w.visit(root, false)
}

// become gives a directory a new resolved path. ANOTHER PATH IS ANOTHER
// DIRECTORY: nothing known of the one it was answers for it.
func (n *dirNode) become(path string) {
	n.path, n.trusted, n.dirs, n.files = path, false, nil, nil
}

// visit brings one directory up to date and walks what is under it. The
// node's path is set by its parent. A REMEMBERED directory lies under one that
// could not be read: no directory of it is asked about, and its files are
// answered as they last were.
func (w *walk) visit(node *dirNode, remembered bool) {
	if !remembered {
		present, readable := w.refresh(node)
		if !present {
			node.trusted, node.dirs, node.files = false, nil, nil
			return
		}
		remembered = !readable
	}
	if remembered {
		w.d.unread[node.path] = true
		w.d.keepScanFailure(node.path)
		for _, file := range node.files {
			w.found[file.shape] = append(w.found[file.shape], found{file: file, remembered: true})
		}
		for _, dir := range node.dirs {
			w.visit(dir, true)
		}
		return
	}
	registered := false
	for _, file := range node.files {
		if path := w.pathOf(node, file.name, file.path, file.link); path != file.path {
			file.path, file.answered = path, nil
			file.target, file.ok = w.d.classifyPath(path)
		}
		w.found[file.shape] = append(w.found[file.shape], found{file: file})
		// One call answers for every file that lies in this directory; a
		// symlink's own directory is wherever it resolved to.
		if file.link {
			w.register(file.path)
		} else if !registered {
			w.register(file.path)
			registered = true
		}
	}
	for _, dir := range node.dirs {
		if path := w.pathOf(node, dir.name, dir.path, dir.link); path != dir.path {
			dir.become(path)
		}
		if node.level == projectsLevel && !dir.link {
			// A PROJECT DIRECTORY IS A CANDIDATE BEFORE IT HOLDS ANYTHING. One
			// the vendor created and has not written a transcript into yet has
			// no file to be registered from, and it is the single most likely
			// directory in the tree to gain one. It is registered before it is
			// listed, so a file landing in between moves it past its candidacy.
			w.d.registerDir(dir.path)
		}
		w.visit(dir, false)
	}
}

// pathOf is the resolved path of an entry of node: the one it already has, for
// an entry that is not a symlink, and resolved again for one that may be.
func (w *walk) pathOf(node *dirNode, name, known string, link bool) string {
	if link {
		return w.follow(filepath.Join(node.path, name), known)
	}
	if known != "" {
		return known
	}
	return filepath.Join(node.path, name)
}

// follow resolves every symlink on a path, whose last answer was known (empty
// when there was none).
//
// A PATH THE PROCESS COULD NOT FOLLOW still leads where it last led. One that
// dangles, or that loops (which names no path), leads nowhere, and is known by
// its own path.
func (w *walk) follow(path, known string) string {
	resolved, err := w.d.files.EvalSymlinks(path)
	if err == nil {
		return resolved
	}
	var refused *fs.PathError
	if known != "" && errors.As(err, &refused) && !disk.Gone(err) {
		return known
	}
	return Normalize(path)
}

// refresh stats one directory and lists it again when its stamp moved or its
// last listing is not trusted. present is false for a path that is no
// directory, and readable is false for one the process could not read.
func (w *walk) refresh(node *dirNode) (present, readable bool) {
	w.d.metrics.directories.WithLabelValues(directoryStatted).Inc()
	info, err := w.d.files.Stat(node.path)
	switch {
	case disk.Gone(err):
		return false, false
	case err != nil:
		w.d.stateScanFailure(node.path, err)
		return true, false
	case !info.IsDir():
		return false, false
	}
	stamp := filestamp.Of(info)
	if !node.trusted || stamp != node.stamp {
		node.trusted = false
		w.d.metrics.directories.WithLabelValues(directoryListed).Inc()
		if err := w.list(node); disk.Gone(err) {
			return false, false
		} else if err != nil {
			w.d.stateScanFailure(node.path, err)
			return true, false
		}
		// THE STAMP KEPT IS THE ONE READ BEFORE THE LISTING, so a change made
		// while the listing was in flight has moved past it.
		node.stamp, node.trusted = stamp, stamp.SettledBy(w.look)
	}
	w.d.endScanFailure(node.path, "it can be read again and its targets are up to date")
	return true, true
}

// list reads a directory's entries into node, keeping what is known of every
// entry that is still there. On an error node keeps its last listing.
func (w *walk) list(node *dirNode) error {
	if node.level == nil {
		names, err := w.d.files.ReadNames(node.path)
		if err != nil {
			return err
		}
		level := spoolRootLevel(node.path, names)
		entries := make([]entry, 0, len(names))
		for _, name := range names {
			// What the entry is was not asked, so it is taken for a link.
			entries = append(entries, entry{name: name, dir: true, link: true})
		}
		node.take(level, entries)
		return nil
	}
	listed, err := w.d.files.ReadDir(node.path)
	if err != nil {
		return err
	}
	entries := make([]entry, 0, len(listed))
	for _, e := range listed {
		link := e.Type()&fs.ModeSymlink != 0
		entries = append(entries, entry{name: e.Name(), dir: link || e.IsDir(), link: link})
	}
	node.take(node.level, entries)
	return nil
}

// entry is one name of a listing: whether it can be a directory, and whether
// it can be a symlink.
type entry struct {
	name      string
	dir, link bool
}

// take replaces a directory's entries with a new listing's. An entry that was
// there before keeps its node, and with it what is known below it; that is
// safe for a directory replaced by another of its name, because the stamp the
// node is checked against holds the inode.
func (n *dirNode) take(level *level, entries []entry) {
	dirs := make(map[string]*dirNode, len(n.dirs))
	for _, dir := range n.dirs {
		dirs[dir.name] = dir
	}
	files := make(map[string]*fileNode, len(n.files))
	for _, file := range n.files {
		files[file.name] = file
	}
	n.dirs, n.files = nil, nil
	for _, e := range entries {
		// AN ENTRY'S NAME DECIDES, not its type, for a file: a symlink is
		// followed whatever it points at, and a glob matched by name alone.
		if level.file != nil {
			if shape := level.file(e.name); shape != shapeNone {
				file := files[e.name]
				if file == nil || file.link != e.link {
					file = &fileNode{name: e.name, shape: shape, link: e.link}
				}
				n.files = append(n.files, file)
			}
		}
		if level.below == nil || !e.dir {
			continue
		}
		next := level.below(e.name)
		if next == nil {
			continue
		}
		dir := dirs[e.name]
		if dir == nil || dir.link != e.link || dir.level != next {
			dir = &dirNode{name: e.name, level: next, link: e.link}
		}
		n.dirs = append(n.dirs, dir)
	}
}

// stateScanFailure states, ONCE PER DIRECTORY PER CONDITION, that a full scan
// could not read a directory; a repeat of the same condition is verbose, as
// stateProbeFailure's is.
func (d *Discoverer) stateScanFailure(dir string, err error) {
	detail := err.Error()
	bound := d.log.With(logging.Context{Operation: "discover-scan", Path: dir})
	last := d.scanFailures[dir]
	d.scanFailures[dir] = scanFailure{detail: detail, pass: d.pass}
	if last.detail == detail {
		bound.LogVerbose("a full scan still cannot read this directory for the same reason; it keeps the targets of its last listing: {cause}", logging.Values{"cause": err.Error()})
		return
	}
	bound.With(logging.Context{Level: "warn"}).Log(
		"a full scan could not read this directory, so it keeps the targets of its last listing and a file created under it is not found until a scan can read it again: {cause}", logging.Values{"cause": err.Error()})
}

// scanFailure is the last failure stated for a directory, and the last pass
// that met it (Discoverer.pass).
type scanFailure struct {
	detail string
	pass   uint64
}

// endScanFailure ends a directory's stated failure, if it has one.
func (d *Discoverer) endScanFailure(dir, why string) {
	if _, failed := d.scanFailures[dir]; !failed {
		return
	}
	delete(d.scanFailures, dir)
	d.log.With(logging.Context{Operation: "discover-scan", Path: dir}).
		Log("the directory a full scan could not read no longer fails: {why}", logging.Values{"why": why})
}

// keepScanFailure keeps the stated failure of a directory this pass met but did
// not ask about, because it lies under one that could not be read.
func (d *Discoverer) keepScanFailure(dir string) {
	if failure, failed := d.scanFailures[dir]; failed {
		failure.pass = d.pass
		d.scanFailures[dir] = failure
	}
}

// endGoneScanFailures ends, after a pass, the failure of every directory the
// pass did not meet: it is gone, or a directory above it is, or a symlink to it
// points elsewhere.
func (d *Discoverer) endGoneScanFailures() {
	for dir, failure := range d.scanFailures {
		if failure.pass != d.pass {
			d.endScanFailure(dir, "it is no longer in the tree")
		}
	}
}
