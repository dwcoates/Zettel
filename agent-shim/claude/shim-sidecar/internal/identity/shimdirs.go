package identity

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"zettel/shim-claude-sidecar/internal/disk"
	"zettel/shim-claude-sidecar/internal/filestamp"
	"zettel/shim-claude-sidecar/internal/logging"
)

// THE RECORDS ARE KEPT PER SHIM DIRECTORY AND READ AGAIN ONLY WHERE THEY MOVED.
//
// OPTIMIZATION (2026-12-24). A refresh used to read every agent-id.json and
// every link file again: 274 and 81 files, 28ms of CPU and 117ms of wall, on
// every rescan and on every poll tick whose change probe found anything. The
// shim writes every record by tmp-and-rename or by removal, inside
// `<state>/shim/<key>` or its `vendor-id`, and each of those moves the stamp of
// the directory it happens in. So a refresh stats the directories and reads
// the records of the ones that moved. What was read under a stamp too fresh to
// believe is read again on the next look (filestamp.SettledBy).

// shimDir is one `<state>/shim/<key>` and the records last read from it.
type shimDir struct {
	path string
	// own and links are the stamps of the directory and of its vendor-id from
	// just before the records were read. What is not there has the zero stamp.
	own, links filestamp.Stamp
	// trusted says the records stand while neither stamp moves. A directory
	// holding a record that could not be used is never trusted, so a record
	// repaired in place is found.
	trusted bool
	// unread says something here could not be read, which no event will say is
	// over.
	unread bool

	agent   *agentIDRecord
	vendors []vendorLink
}

// vendorLink is one link record and the file of `vendor-id` it was read from.
type vendorLink struct {
	file   string
	record vendorLinkRecord
}

// moves is what a reread found changed.
type moves struct {
	// records says some record appeared, changed or went.
	records bool
	// links says some vendor-id directory moved, the one event that can make a
	// remembered miss wrong.
	links bool
}

// recordsRoot is the directory whose entries are the shim directories.
func (i *Index) recordsRoot() string { return filepath.Join(i.stateDir, "shim") }

// look brings the kept records up to date with the disk: one stat of
// `<state>/shim` and two per directory in it find what moved, and Reread reads
// that and nothing else.
func (i *Index) look() {
	read := i.rereadMoved(func(dir *shimDir) bool {
		own, links, err := i.stampsOf(dir.path)
		return err != nil || own != dir.own || links != dir.links
	})
	i.log.With(logging.Context{Operation: "identity-refresh"}).LogVerbose(
		"looked at the shim's identity records under {state_dir}: {directories} director(ies), {read} read again; {originals_length} minted identit(ies), {links_length} vendor-session link(s)", logging.Values{"state_dir": i.stateDir, "directories": len(i.dirs), "read": read, "originals_length": len(i.originals), "links_length": len(i.links)})
}

// lookAtLinks is look for the link directories alone, by one stat of each.
func (i *Index) lookAtLinks() {
	i.rereadMoved(func(dir *shimDir) bool {
		links, err := i.stampOf(vendorDirOf(dir.path))
		return err != nil || links != dir.links
	})
}

// rereadMoved rereads the list of shim directories if it moved, and then every
// directory that moved says did or whose last read is not to be trusted. It
// answers how many directories were read.
func (i *Index) rereadMoved(moved func(*shimDir) bool) int {
	root := i.recordsRoot()
	if stamp, err := i.stampOf(root); err != nil || !i.rootTrusted || stamp != i.root {
		i.Reread(root)
	}
	var dirs []string
	for _, dir := range i.dirs {
		if !dir.trusted || moved(dir) {
			dirs = append(dirs, dir.path)
		}
	}
	i.Reread(dirs...)
	return len(dirs)
}

// vendorDirOf is the directory of a shim directory's links.
func vendorDirOf(dir string) string { return filepath.Join(dir, "vendor-id") }

// Reread reads again ONLY THE NAMED DIRECTORIES, whatever their stamps say, and
// brings every answer up to date with what it found. It is the one way a record
// enters or leaves the index: the refreshes hand it the directories whose
// stamps moved, and a caller told by other means that one changed hands it that
// one.
//
// A directory is `<state>/shim`, a `<state>/shim/<key>` or that one's
// `vendor-id`. The first is a question about which workspaces there are: it is
// listed, a workspace that is gone leaves the index with its records, and one
// that is new is read. Either of the others reads that workspace's records. A
// workspace the listing does not know yet is looked for by listing again. Any
// other path is a defect in the caller and panics.
//
// WHAT COULD NOT BE READ IS NOT WHAT IS GONE. A directory that vanished takes
// its records with it. One the process could not read keeps them, states the
// failure once, and is asked again on the next look: reading a full file table
// as "no workspace has a record" would end every live conversation at once. A
// record file that could not be read keeps what was last read from it likewise.
func (i *Index) Reread(dirs ...string) {
	if len(dirs) == 0 {
		return
	}
	at := i.now()
	var moved moves
	for _, path := range dirs {
		if path == i.recordsRoot() {
			i.list(at, &moved)
			continue
		}
		if dir := i.shimDirOf(path); dir != nil {
			i.read(dir, at, &moved)
			continue
		}
		i.list(at, &moved)
	}
	if moved.records {
		i.rebuild()
		i.unreported = true
	}
	if moved.links {
		i.dropMisses()
	}
}

// shimDirOf is the kept directory that path is or is the vendor-id of, or nil
// when the last listing held none.
func (i *Index) shimDirOf(path string) *shimDir {
	key, below := strings.CutPrefix(path, i.recordsRoot()+string(filepath.Separator))
	key, rest, nested := strings.Cut(key, string(filepath.Separator))
	if !below || key == "" || nested && rest != "vendor-id" {
		panic("identity: " + path + " is not a directory of identity records under " + i.recordsRoot())
	}
	own := filepath.Join(i.recordsRoot(), key)
	n, known := slices.BinarySearchFunc(i.dirs, own, func(dir *shimDir, path string) int { return strings.Compare(dir.path, path) })
	if !known {
		return nil
	}
	return i.dirs[n]
}

// list lists `<state>/shim`, forgets every directory it no longer holds and
// reads every one it did not hold before. No root at all (a sidecar beside a
// daemon that has started no shim) is an empty one.
func (i *Index) list(at time.Time, moved *moves) {
	root := i.recordsRoot()
	stamp, err := i.stampOf(root)
	var entries []fs.DirEntry
	if err == nil && stamp != (filestamp.Stamp{}) {
		entries, err = i.files.ReadDir(root)
	}
	i.rootUnread = err != nil && !disk.Gone(err)
	if i.rootUnread {
		i.rootTrusted = false
		i.unreadable(root, err)
		return
	}
	known := make(map[string]*shimDir, len(i.dirs))
	for _, dir := range i.dirs {
		known[dir.path] = dir
	}
	// ReadDir answers in name order, which shimDirOf searches by.
	dirs := make([]*shimDir, 0, len(entries))
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		dir := known[path]
		if dir == nil {
			dir = &shimDir{path: path}
			i.read(dir, at, moved)
		}
		delete(known, path)
		dirs = append(dirs, dir)
	}
	for path, removed := range known {
		i.forgetFailure(path)
		moved.records = moved.records || removed.agent != nil || len(removed.vendors) > 0
		moved.links = moved.links || removed.links != filestamp.Stamp{}
	}
	i.dirs, i.root, i.rootTrusted = dirs, stamp, stamp.SettledBy(at)
	i.readable(root)
}

// read reads one shim directory's records. One that is gone holds none: its
// name stands in the listing until the root is listed again, and costs a stat a
// look until then.
func (i *Index) read(dir *shimDir, at time.Time, moved *moves) {
	dir.unread = false
	own, links, err := i.stampsOf(dir.path)
	var agent *agentIDRecord
	var vendors []vendorLink
	sound := true
	if err == nil && own != (filestamp.Stamp{}) {
		agent, vendors, sound, err = i.readRecords(dir, links != filestamp.Stamp{})
	}
	if err != nil {
		dir.trusted, dir.unread = false, true
		i.unreadable(dir.path, err)
		return
	}
	i.readable(dir.path)
	moved.records = moved.records || !sameRecords(dir, agent, vendors)
	moved.links = moved.links || links != dir.links
	dir.own, dir.links, dir.agent, dir.vendors = own, links, agent, vendors
	dir.trusted = sound && own.SettledBy(at) && links.SettledBy(at)
}

// stampsOf stamps a shim directory and its vendor-id.
func (i *Index) stampsOf(dir string) (own, links filestamp.Stamp, err error) {
	own, err = i.stampOf(dir)
	if err != nil || own == (filestamp.Stamp{}) {
		return own, links, err
	}
	links, err = i.stampOf(vendorDirOf(dir))
	return own, links, err
}

// stampOf stamps one directory, by the zero stamp when there is no directory
// at the path, which is not an error.
func (i *Index) stampOf(path string) (filestamp.Stamp, error) {
	info, err := i.files.Stat(path)
	if disk.Gone(err) || err == nil && !info.IsDir() {
		return filestamp.Stamp{}, nil
	}
	if err != nil {
		return filestamp.Stamp{}, err
	}
	return filestamp.Of(info), nil
}

// readRecords reads one shim directory's records. sound is false when one of
// them could not be read or used, which readJSON and malformed state. An error
// is a vendor-id that could not be listed.
func (i *Index) readRecords(dir *shimDir, linked bool) (agent *agentIDRecord, vendors []vendorLink, sound bool, err error) {
	sound = true
	path := filepath.Join(dir.path, "agent-id.json")
	var record agentIDRecord
	switch i.readJSON(path, &record) {
	case recordRead:
		if record.OriginalVendorSessionID == "" {
			sound = false
			i.malformed(path, "agent-id.json names no original_vendor_session_id, so it cannot say which book its conversation writes to")
			break
		}
		agent = &record
	case recordUnreadable:
		agent, sound, dir.unread = dir.agent, false, true
	case recordUnusable:
		sound = false
	case recordAbsent:
	}
	if !linked {
		return agent, nil, sound, nil
	}
	entries, err := i.files.ReadDir(vendorDirOf(dir.path))
	if err != nil && !disk.Gone(err) {
		return nil, nil, false, err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		link, state := i.readLink(filepath.Join(vendorDirOf(dir.path), entry.Name()))
		sound = sound && (state == recordRead || state == recordAbsent)
		switch state {
		case recordRead:
			vendors = append(vendors, vendorLink{file: entry.Name(), record: link})
		case recordUnreadable:
			dir.unread = true
			if n := slices.IndexFunc(dir.vendors, func(kept vendorLink) bool { return kept.file == entry.Name() }); n >= 0 {
				vendors = append(vendors, dir.vendors[n])
			}
		case recordAbsent, recordUnusable:
		}
	}
	return agent, vendors, sound, nil
}

// sameRecords reports whether a directory's kept records are these.
func sameRecords(dir *shimDir, agent *agentIDRecord, vendors []vendorLink) bool {
	if (dir.agent == nil) != (agent == nil) || agent != nil && *dir.agent != *agent {
		return false
	}
	return slices.Equal(dir.vendors, vendors)
}

// rebuild answers the maps from the kept records. They are built whole,
// because a record that has been REMOVED must stop answering: an index that
// only ever grew would go on booking rows against a link nobody stands behind
// any more.
func (i *Index) rebuild() {
	i.links = map[string]Resolution{}
	i.originals = map[string]string{}
	for _, dir := range i.dirs {
		if dir.agent != nil {
			i.originals[dir.agent.OriginalVendorSessionID] = dir.agent.WorkspaceKey
		}
		for _, link := range dir.vendors {
			i.links[link.record.VendorSessionID] = Resolution{
				Original:     link.record.OriginalVendorSessionID,
				Source:       SourceVendorLink,
				WorkspaceKey: filepath.Base(dir.path),
			}
		}
	}
}

// Unread reports whether a record, or a directory of them, could not be read the
// last time it was asked for. It can be read again without anything here
// changing, so nothing reports that: the caller has to look again.
//
// A record that was read and is no usable one is not among them. The shim
// replaces a record by a rename, which its directory reports.
func (i *Index) Unread() bool {
	return i.rootUnread || slices.ContainsFunc(i.dirs, func(dir *shimDir) bool { return dir.unread })
}

// unreadable states ONCE PER DIRECTORY PER CONDITION that a directory of
// records could not be read; readable ends the condition.
func (i *Index) unreadable(dir string, err error) {
	detail := err.Error()
	bound := i.log.With(logging.Context{Operation: "identity-refresh", Path: dir})
	if i.failures[dir] == detail {
		bound.LogVerbose("this directory of identity records still cannot be read for the same reason; it keeps the records last read from it: {cause}", logging.Values{"cause": err.Error()})
		return
	}
	i.failures[dir] = detail
	bound.With(logging.Context{Level: "warn"}).Log(
		"this directory of identity records could not be read, so it keeps the records last read from it and is read again on the next look: {cause}", logging.Values{"cause": err.Error()})
}

// readable ends a directory's stated read failure, if it has one.
func (i *Index) readable(dir string) {
	if _, failed := i.failures[dir]; !failed {
		return
	}
	delete(i.failures, dir)
	i.log.With(logging.Context{Operation: "identity-refresh", Path: dir}).Log("this directory of identity records can be read again", nil)
}

// forgetFailure ends the stated read failure of a directory that is gone, if it
// has one.
func (i *Index) forgetFailure(dir string) {
	if _, failed := i.failures[dir]; !failed {
		return
	}
	delete(i.failures, dir)
	i.log.With(logging.Context{Operation: "identity-refresh", Path: dir}).Log("this directory of identity records, which could not be read, is gone, and its records with it", nil)
}
