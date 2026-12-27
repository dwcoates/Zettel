package discover

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"zettel/shim-claude-sidecar/internal/disk"
	"zettel/shim-claude-sidecar/internal/logging"
)

// A NEW FILE IS FOUND AS IT IS MADE, NOT AT THE NEXT RESCAN.
//
// Scan is the full enumeration and it runs on RescanInterval (30s by default),
// so on its own a transcript the vendor created one instant after a scan waits
// out the whole interval before anything reads a byte of it. A realtest
// measured that on 2026-09-13: a fresh workspace's first turn concluded at
// 23:22:44, the vendor wrote its transcript at 23:22:44, and the sidecar's
// tail-pickup came at 23:23:14. Narrowing the scan is refused (owner's standing
// rule: it "only serves to obfuscate inefficiency"), and so is running it more
// often, which would spend its whole cost to notice a handful of new files.
//
// SO THE DIRECTORY IS ASKED, NOT THE FILES. A file that appears is a change to
// the directory it appears in, which the kernel reports once for the whole
// directory. The candidate set (Dirs) is every directory a discoverable file
// has been seen in, its ancestors, and each projects root with its children:
// some 190 directories on the owner's machine. The sidecar has the kernel watch
// each one and hands ScanChanged the ones it named.
//
// ONLY WHAT IS NEW IN A NAMED DIRECTORY IS CLASSIFIED. Classifying resolves
// symlinks and reads an agent's meta file, and doing it again for every file of
// a changed directory cost 0.58s of CPU over 21 changed directories
// (2026-12-24). So the entries already classified are remembered by name, from
// an enumeration or from a full Scan (NoteScanned), until the caller finds the
// file gone (Forget). A transcript held for its meta file is not settled and is
// never remembered, so the change its meta file makes to the directory
// classifies it again.
//
// A HOLD FOUND AT ONCE IS NOT STATED AT ONCE. The vendor writes a subagent's
// transcript and its meta file one after the other, and a look the kernel
// prompted lands between the two almost every time. Such a hold is kept
// unstated until a second look, a second later (RecheckHolds) or the full
// Scan's, finds it standing, so the ordinary start of a subagent warns nobody.
//
// SCAN REMAINS THE BACKSTOP (tree.go), at its own interval, for what the
// kernel is not asked about:
//
//   - a directory nothing has ever put a discoverable file in, and whose parent
//     has not changed since boot, is not a candidate yet;
//   - the spool ROOT is deliberately not a candidate (see registerSpool);
//   - a directory the kernel refused to watch is compared by its mtime at every
//     look instead, so a write inside one mtime tick can hide in it.

// maxProbeDepth bounds how far below ONE changed directory a re-enumeration
// walks. The deepest level the tree holds (tree.go) is
// projects/<slug>/<session>/subagents/workflows/wf_<id>/, five levels under a
// projects root, so five is the whole tree and never a truncation of it. The
// bound exists because a re-enumeration follows directories it has not seen
// before, and an unbounded walk under a directory the vendor nested something
// unexpected in would be a full recursive crawl on one mtime bump.
const maxProbeDepth = 5

// ChangedDir is one enumerated directory with every target it holds that was
// not classified before, and every one still held for its meta file. Which files
// are already being read is the reader's bookkeeping, not discovery's.
type ChangedDir struct {
	Dir     string
	Targets []Target
}

// probeItem is one directory queued for this pass. named marks one that is
// enumerated whatever its mtime says: the kernel reported it, or this pass
// discovered it.
type probeItem struct {
	dir   string
	depth int
	named bool
}

// Dirs answers every candidate directory, in a stable order.
func (d *Discoverer) Dirs() []string { return sortedDirs(d.probed) }

// IsCandidate reports whether path is a candidate directory.
func (d *Discoverer) IsCandidate(path string) bool {
	_, known := d.probed[path]
	return known
}

// ScanChanged enumerates the candidate directories in dirs, and whatever
// directories it finds new under them. One mapped to true is known to have
// changed and is enumerated whatever its mtime; one mapped to false is only
// looked at, and enumerated when its mtime moved since its last enumeration.
//
// A DIRECTORY THAT VANISHED IS AN ORDINARY END, NOT A FAULT. Vendor session
// directories, workflow directories and task spools are deleted all the time,
// and a candidate that is gone simply stops being a candidate: it is dropped
// from the set and states nothing. A probe that fails for ANY OTHER reason is a
// fault an operator has to see — the directory is real and unreadable, and
// every file under it waits — so it is stated, ONCE per directory per condition
// (see stateProbeFailure), and the directory is among the unread ones answered:
// its change was reported once, so it is the caller's to look at again.
func (d *Discoverer) ScanChanged(dirs map[string]bool) (out []ChangedDir, unread []string) {
	queue := make([]probeItem, 0, len(dirs))
	for dir, named := range dirs {
		if d.IsCandidate(dir) {
			queue = append(queue, probeItem{dir: dir, named: named})
		}
	}
	sort.Slice(queue, func(i, j int) bool { return queue[i].dir < queue[j].dir })
	d.looking = true
	defer func() { d.looking = false }()
	stats, changed, found := 0, 0, 0
	// The queue GROWS as directories discovered by this pass are appended, so it
	// is walked by index rather than ranged over.
	for i := 0; i < len(queue); i++ {
		item := queue[i]
		stats++
		info, err := os.Stat(item.dir)
		if err != nil {
			if disk.Gone(err) {
				d.forgetDir(item.dir)
				continue
			}
			d.stateProbeFailure(item.dir, err)
			unread = append(unread, item.dir)
			continue
		}
		if !info.IsDir() {
			// The name is a file now. It holds no candidates and never will
			// under this name; the full rescan owns whatever replaced it.
			d.forgetDir(item.dir)
			continue
		}
		if !item.named && info.ModTime().Equal(d.probed[item.dir]) {
			continue
		}
		entries, err := os.ReadDir(item.dir)
		if err != nil {
			if disk.Gone(err) {
				// Deleted between the stat and the read. Ordinary, and stated as
				// nothing: the ruling is explicit that a vanishing directory is
				// not an error record.
				d.forgetDir(item.dir)
				continue
			}
			d.stateProbeFailure(item.dir, err)
			unread = append(unread, item.dir)
			continue
		}
		changed++
		// THE MTIME RECORDED IS THE ONE READ BEFORE THE ENUMERATION, so a file
		// written while the ReadDir was in flight leaves a directory whose mtime
		// no longer matches and is enumerated at the next look rather than lost.
		d.probed[item.dir] = info.ModTime()
		delete(d.probeFailures, item.dir)
		var targets []Target
		// The entries that are gone are forgotten with the old set, so a name
		// used again is classified again.
		before, listed := d.listed[item.dir], make(map[string]bool, len(entries))
		d.listed[item.dir] = listed
		for _, entry := range entries {
			path := filepath.Join(item.dir, entry.Name())
			if entry.IsDir() {
				if item.depth >= maxProbeDepth {
					continue
				}
				if _, known := d.probed[path]; known {
					continue
				}
				// A directory this pass has never seen is enumerated on the spot:
				// what made its parent change may well be inside it, one level
				// down, and was there before anything could watch it.
				d.probed[path] = time.Time{}
				queue = append(queue, probeItem{dir: path, depth: item.depth + 1, named: true})
				continue
			}
			if !discoverable(entry.Name()) {
				continue
			}
			if before[entry.Name()] {
				listed[entry.Name()] = true
				continue
			}
			target, ok := d.Classify(path)
			// A LINK THAT LEADS TO A HELD TRANSCRIPT IS SETTLED: what is held is
			// the transcript, by its own name in its own directory.
			leads := entry.Type()&os.ModeSymlink != 0 && target.Path != path
			if !target.MetaMissing || leads {
				listed[entry.Name()] = true
			}
			if ok {
				targets = append(targets, target)
			}
		}
		if len(targets) == 0 {
			continue
		}
		found += len(targets)
		out = append(out, ChangedDir{Dir: item.dir, Targets: targets})
	}
	d.log.With(logging.Context{Operation: "discover-change"}).LogVerbose(
		"change probe: {stats} candidate director(ies) stat'd, {changed} changed, {found} target(s) re-enumerated", logging.Values{"stats": stats, "changed": changed, "found": found})
	return out, unread
}

// discoverable reports whether an entry's name can be a target's at all. Every
// shape Classify knows ends in one of these two.
func discoverable(name string) bool {
	return strings.HasSuffix(name, ".jsonl") || strings.HasSuffix(name, ".output")
}

// NoteScanned remembers the targets a full Scan classified, so an enumeration
// does not classify them again. It answers the directories enumerated before
// which held one that no enumeration had seen: a change to them was never
// looked at. A target the scan answered from memory says nothing of what its
// directory holds now, which an enumeration may know better.
func (d *Discoverer) NoteScanned(targets []Target) []string {
	unseen := map[string]time.Time{}
	fresh := map[string]bool{}
	for _, target := range targets {
		if target.MetaMissing || d.Unread(target.Path) {
			continue
		}
		dir, name := filepath.Split(target.Path)
		dir = filepath.Clean(dir)
		if !d.IsCandidate(dir) {
			continue
		}
		listed := d.listed[dir]
		if listed == nil {
			listed = map[string]bool{}
			d.listed[dir] = listed
			fresh[dir] = true
		}
		classified, known := listed[name]
		if classified {
			continue
		}
		listed[name] = true
		if fresh[dir] || known && isLink(target.Path) {
			// A LINK THAT LEADS NOWHERE IS FORGOTTEN AS OFTEN AS IT IS OFFERED,
			// and its directory never changed.
			continue
		}
		unseen[dir] = time.Time{}
	}
	return sortedDirs(unseen)
}

// Forget has the next enumeration of its directory classify a file again: the
// caller found it gone and forgot it, so a file that takes the name is new to it.
//
// THE NAME IS KEPT AS FORGOTTEN, not dropped, because a link whose target is gone
// is found gone while its own name is still there: NoteScanned would take the
// name for a change that was never looked at, after every scan.
func (d *Discoverer) Forget(path string) {
	if listed, name := d.listed[filepath.Dir(path)], filepath.Base(path); listed[name] {
		listed[name] = false
	}
}

// isLink reports whether path is itself a symlink. One that cannot be asked
// about is not known to be one.
func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// noteReleased remembers a transcript whose hold ended, however that was found
// out, like any other that is classified.
func (d *Discoverer) noteReleased(path string) {
	if listed := d.listed[filepath.Dir(path)]; listed != nil {
		listed[filepath.Base(path)] = true
	}
}

// LookAt classifies one path the kernel reported.
func (d *Discoverer) LookAt(path string) (Target, bool) {
	d.looking = true
	defer func() { d.looking = false }()
	return d.Classify(path)
}

// UnstatedHolds answers the transcripts held since a look and not stated yet,
// by the meta file each waits for.
func (d *Discoverer) UnstatedHolds() map[string]string {
	out := map[string]string{}
	for path, h := range d.holds {
		if h.unstated {
			out[strings.TrimSuffix(path, ".jsonl")+".meta.json"] = path
		}
	}
	return out
}

// RecheckHolds classifies every transcript whose hold is unstated once more,
// which states the holds that still stand, and answers the ones that do not.
func (d *Discoverer) RecheckHolds() []Target {
	var paths []string
	for path, h := range d.holds {
		if h.unstated {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	var released []Target
	for _, path := range paths {
		if _, err := os.Lstat(path); disk.Gone(err) {
			// It went before its hold was ever stated: there is nothing to say.
			delete(d.holds, path)
			continue
		}
		if target, ok := d.Classify(path); ok && !target.MetaMissing {
			released = append(released, target)
		}
	}
	return released
}

// holdUnstated records a hold found by a look at a file the kernel had just
// reported, keeping what was last stated about the file for the look that
// states this one.
func (d *Discoverer) holdUnstated(path, reason string, bound *logging.Bound) {
	existing := d.holds[path]
	if existing != nil && existing.reason == reason {
		return
	}
	next := &hold{reason: reason, since: d.now(), unstated: true}
	switch {
	case existing == nil:
	case existing.unstated:
		next.since, next.stated = existing.since, existing.stated
	default:
		next.stated = existing
	}
	d.holds[path] = next
	bound.LogVerbose("transcript held as it was found; the hold is stated if a second look finds it standing", nil)
}

// forgetDir drops a directory from the candidate set. Anything that appears
// under that name again is re-registered by the next full Scan.
func (d *Discoverer) forgetDir(dir string) {
	delete(d.probed, dir)
	delete(d.listed, dir)
	delete(d.probeFailures, dir)
}

// stateProbeFailure states a probe failure that is NOT a vanished directory.
//
// ONCE PER DIRECTORY PER CONDITION. A directory the process cannot read — a
// permission it does not have, an I/O error, a full file table — is looked at
// every second until it can be read, and would otherwise write one record each
// time for as long as the condition lasts.
// That is the same inverted-pyramid flood the discover-meta holds already
// leveled, so the same shape answers it: the first statement of a condition is
// the loud one, a repeat of the SAME condition is verbose, and a CHANGED
// condition is stated again.
func (d *Discoverer) stateProbeFailure(dir string, err error) {
	detail := err.Error()
	bound := d.log.With(logging.Context{Operation: "discover-change", Path: dir})
	if d.probeFailures[dir] == detail {
		bound.LogVerbose("the change probe still cannot read this directory for the same reason: {cause}", logging.Values{"cause": err.Error()})
		return
	}
	d.probeFailures[dir] = detail
	bound.With(logging.Context{Level: "warn"}).Log(
		"the change probe could not read this directory, so a file created under it is found once it can be read, which is tried again every second: {cause}", logging.Values{"cause": err.Error()})
}

// registerAncestors registers the directory a discovered file lives in and
// every directory between it and boundary, EXCLUSIVE of boundary itself.
func (d *Discoverer) registerAncestors(dir, boundary string) {
	prefix := boundary + string(filepath.Separator)
	for current := dir; strings.HasPrefix(current, prefix); current = filepath.Dir(current) {
		d.registerDir(current)
	}
}

// registerSpool registers a discovered spool's own tasks directory and its
// ancestors up to — but never including — the spool root.
//
// THE SPOOL ROOT IS NOT A CANDIDATE, and that is a measurement rather than a
// preference. In production it is /private/tmp, which on the owner's machine
// holds 23539 entries and whose mtime moves whenever anything on the box writes
// a temp file. Making it a candidate would run a full recursive re-enumeration
// of /private/tmp at most of those writes to find the handful of spool trees
// under it — which is the blanket rescan this design exists to avoid.
// A brand-new spool tree is therefore found by the next full Scan; every spool
// under a tree that has already been scanned once is found as it is made.
func (d *Discoverer) registerSpool(path string) {
	d.registerAncestors(filepath.Dir(path), d.spoolRoot)
}

// registerDir adds one directory to the candidate set at the mtime it has now.
//
// IT NEVER RE-STAMPS A DIRECTORY IT ALREADY KNOWS. The stored mtime is the
// probe's memory of what it has already enumerated; overwriting it here — from
// a Scan that ran after a file appeared but before the probe saw it — would
// erase the very change the probe exists to notice.
func (d *Discoverer) registerDir(dir string) {
	if _, known := d.probed[dir]; known {
		return
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		// Nothing to probe. A directory that appears later is registered by the
		// scan that first finds something under it, or by its parent's enumeration.
		return
	}
	d.probed[dir] = info.ModTime()
}

// sortedDirs answers a stable iteration order for the candidate set, so one
// pass's records and one pass's discovery order do not depend on map ordering.
func sortedDirs(dirs map[string]time.Time) []string {
	out := make([]string, 0, len(dirs))
	for dir := range dirs {
		out = append(out, dir)
	}
	sort.Strings(out)
	return out
}
