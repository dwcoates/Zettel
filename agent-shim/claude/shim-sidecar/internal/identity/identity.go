// Package identity resolves a vendor session id to the conversation's ORIGINAL
// vendor session id — the shim-minted main AgentId a transcript's records must
// be booked under.
//
// WHY THIS EXISTS. A `/clear` (and a `forkSession`) mints a NEW vendor session
// id and a NEW transcript file, and NOTHING IN EITHER FILE LINKS THEM: across
// the shim's 1,107-transcript survey no `forkedFrom`, `parentSessionId` or
// `resumedFrom` key exists, and the SDK's own ForkSessionResult is
// `{ sessionId }` alone. A file-plane reader that books the rotated
// transcript's records under the id its FILENAME carries opens a second book
// for one conversation — and the store rightly refuses the batch ("would move
// the row from book A to book B — an upsert supersedes a row's content, never
// its identity"), because the same rows already exist under the original.
//
// SO THE SHIM WRITES THE LINK THE FILES LACK, and this package is its file-only
// reader. Two shapes under `$ZETTEL_STATE_DIR/shim/<workspace-key>/`, both
// written by agent-shim/claude/shim/src/engine/identity.ts and both read here
// under the field names that file declares as the on-disk contract:
//
//	agent-id.json            {original_vendor_session_id, workspace_key, minted_at_ms}
//	vendor-id/<vendor>.json  {vendor_session_id, original_vendor_session_id, linked_at_ms}
//
// THE WORKSPACE KEY IS NEVER DERIVED HERE, only read. The shim keys the
// directory by md5(cwd)[:8] of the workspace it was spawned in; the sidecar
// knows a transcript by a config-root path whose project segment is the
// vendor's LOSSY, non-invertible cwd slug, so anything this package computed
// from it would be a guess. The directories are ENUMERATED instead — every
// entry of `<state>/shim` — and the key is whatever the records themselves say.
//
// NO STATE DIR MEANS NO RESOLUTION, NOT A GUESS. An Index with an empty state
// dir answers every id with itself, which is the reader's behavior before this
// package existed: a transcript with no identity record on disk is booked by
// its own id, exactly as R9's resume rule derives it.
package identity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"zettel/shim-claude-sidecar/internal/disk"
	"zettel/shim-claude-sidecar/internal/filestamp"
	"zettel/shim-claude-sidecar/internal/logging"
)

// Source names WHERE a resolution came from, so a record can say whether an
// answer was read off the shim's files or is the reader's own default.
type Source string

const (
	// SourceVendorLink: a `vendor-id/<id>.json` pointer named the original.
	// This is the rotation case — the id on the transcript is NOT the book.
	SourceVendorLink Source = "vendor_link"
	// SourceAgentIDRecord: the id IS an `agent-id.json`'s
	// original_vendor_session_id, so it is its own book, stated by the shim
	// rather than assumed.
	SourceAgentIDRecord Source = "agent_id_record"
	// SourceUnrecorded: no identity record names this id. It is its own book by
	// the R9 resume rule, which is a derivation and is logged as one.
	SourceUnrecorded Source = "unrecorded"
)

// Resolution is one answer: the book, where it came from, and the workspace
// whose shim wrote the record (empty when nothing did).
type Resolution struct {
	Original     string
	Source       Source
	WorkspaceKey string
}

// Rotated reports that the transcript's own id is NOT its book.
func (r Resolution) Rotated(vendorSessionID string) bool {
	return r.Original != "" && r.Original != vendorSessionID
}

// agentIDRecord is engine/identity.ts's AgentIdentityRecord. The json tags are
// that file's declared on-disk contract and are the reason this struct exists
// rather than a map.
type agentIDRecord struct {
	OriginalVendorSessionID string `json:"original_vendor_session_id"`
	WorkspaceKey            string `json:"workspace_key"`
	MintedAtMs              int64  `json:"minted_at_ms"`
}

// vendorLinkRecord is engine/identity.ts's VendorSessionLink.
type vendorLinkRecord struct {
	VendorSessionID         string `json:"vendor_session_id"`
	OriginalVendorSessionID string `json:"original_vendor_session_id"`
	LinkedAtMs              int64  `json:"linked_at_ms"`
}

// Index is the in-memory view of the shim's identity files.
//
// IT IS NOT SAFE FOR CONCURRENT USE, and does not need to be: every caller runs
// on the sidecar's single cycle goroutine, exactly like the owner index beside
// it.
type Index struct {
	stateDir string
	log      *logging.Bound

	// links maps a ROTATED vendor session id to its original.
	links map[string]Resolution
	// originals maps an original vendor session id to the workspace key whose
	// agent-id.json states it.
	originals map[string]string
	// warned remembers the record files whose defect has already been stated,
	// so a refresh every few seconds does not repeat one line forever while a
	// file stays broken. It SURVIVES a refresh, exactly as discover's warnedMeta
	// does: the defect is a property of the file, not of the pass that saw it.
	warned map[string]bool

	// unlinked remembers the ids the fallback glob looked for and did not find
	// SINCE THE LAST REFRESH, so a miss costs one glob per refresh rather than
	// one per read.
	//
	// THE MISS USED TO BE RE-CHECKED EVERY TIME, and that was a defensible
	// reading of a cost that turned out to be wrong. "No record names this id"
	// is indeed the answer a rotation invalidates, but the re-check is not
	// per-rescan: `rekeyRotations` runs it FOR EVERY WATCHER ON EVERY POLL TICK.
	// On the owner's machine that is ~2900 globs a second, ~1100 of them for
	// cold runs whose ids will never resolve — a 10s `sample` of the live
	// sidecar (pid 96084) found it holding 76-101% of a core in steady state,
	// inside filepath.Glob under Resolve, with poll ticks running seconds long.
	//
	// THE CACHE IS BOUNDED BY THE ONE EVENT THAT CAN FALSIFY IT: a link file
	// appearing. `RecheckLinks` asks the DIRECTORIES whether that has happened —
	// one stat per workspace, a constant per read rather than one glob per
	// watcher — and clears the map when it has; `Refresh` clears it outright. A
	// positive answer the fallback glob finds is still cached exactly as before,
	// and a miss is still re-globbed the moment anything writes a link.
	unlinked map[string]bool
	// dirs is every `<state>/shim/<key>` with the records last read from it, in
	// path order, and root the stamp of `<state>/shim` they were listed under,
	// which rootTrusted says still stands while it does not move (shimdirs.go).
	dirs        []*shimDir
	root        filestamp.Stamp
	rootTrusted bool
	// rootUnread says they could not be listed (Unread).
	rootUnread bool
	// failures is the last failure stated for each directory of records.
	failures map[string]string
	// unreported says a record changed that no RefreshIfMoved has reported yet.
	unreported bool
	// files is the disk and now the clock its stamps are judged against, seams
	// for the suites.
	files disk.FS
	now   func() time.Time
	// globs counts filepath.Glob calls, for the suite that pins the poll
	// path's cost.
	globs int
}

// New builds an index over one state root. An empty stateDir builds an index
// that resolves nothing, which is the honest answer when no state root was
// configured.
func New(stateDir string, log *logging.Bound) *Index {
	return &Index{
		stateDir:  stateDir,
		log:       log,
		links:     map[string]Resolution{},
		originals: map[string]string{},
		unlinked:  map[string]bool{},
		warned:    map[string]bool{},
		failures:  map[string]string{},
		files:     disk.OS{},
		now:       time.Now,
	}
}

// Refresh re-reads every identity record under the state root, whatever the
// directories' stamps say, and drops every remembered miss.
//
// It is the net under the kept records: the rescan runs it every few minutes
// (missClearInterval), so a record changed in a way no stamp showed is found. A
// missing state root is NOT an error: the sidecar may be running beside a
// daemon that has not started a shim yet. What it finds changed is not left for
// RefreshIfMoved to report, because the rescan that runs it offers every
// discovered file itself.
func (i *Index) Refresh() {
	if i.stateDir == "" {
		return
	}
	i.rootTrusted = false
	for _, dir := range i.dirs {
		dir.trusted = false
	}
	i.look()
	i.dropMisses()
	i.unreported = false
}

// RefreshKeepingMisses brings the records up to date, reading again only the
// directories that moved, and keeps the remembered misses unless a link can
// have appeared.
//
// THE NEGATIVE CACHE GOES ONLY IF A LINK CAN HAVE APPEARED. A miss is falsified
// by exactly one event, a link file landing, and that moves its `vendor-id`
// directory's stamp. This ran on every poll tick that found a changed
// directory, and an active session creates files nearly every second; clearing
// the misses on each one sent every watcher back to a per-id glob over every
// shim directory, which held 74% of the sidecar's CPU (2026-09-24 profile,
// 2085 watchers, 132 shim directories).
func (i *Index) RefreshKeepingMisses() {
	if i.stateDir == "" {
		return
	}
	i.look()
}

// dropMisses forgets every id a lookup did not find, so the next one asks the
// disk again.
func (i *Index) dropMisses() {
	if len(i.unlinked) == 0 {
		return
	}
	i.log.With(logging.Context{Operation: "identity-recheck", Repeat: logging.Repeat(len(i.unlinked))}).LogVerbose(
		"the shim's identity records were read again; {unlinked_length} remembered miss(es) are dropped so the next lookup asks the disk again", logging.Values{"unlinked_length": len(i.unlinked)})
	i.unlinked = map[string]bool{}
}

// RefreshIfMoved is RefreshKeepingMisses for the ACTIVE SET, which is brought up
// to date after every Reread the kernel prompted, when discovery finds a file and
// once a second while something here could not be read (Unread). It reports
// whether any record appeared, changed or went since it last did.
func (i *Index) RefreshIfMoved() bool {
	if i.stateDir == "" {
		return false
	}
	i.look()
	changed := i.unreported
	i.unreported = false
	return changed
}

// Workspaces answers each workspace key an agent-id.json names, mapped to the
// conversation's ORIGINAL vendor session id — the book that workspace's shim
// writes, as of the last refresh.
func (i *Index) Workspaces() map[string]string {
	out := make(map[string]string, len(i.originals))
	for original, key := range i.originals {
		if key == "" {
			continue
		}
		out[key] = original
	}
	return out
}

// Lookup is Resolve WITHOUT the disk fallback: it answers from the records the
// last refresh read and never globs.
//
// IT IS AN OPTIMIZATION FOR THE ACTIVE-WORKSPACE GATE, which asks about every
// discovered file on every rescan (~2100 on the owner's machine). Resolve's
// miss path is one glob over every workspace's link directory per unrecorded
// id per refresh — the very per-id glob that held most of a core before the
// negative cache existed. The gate does not need it: the active-workspace probe
// refreshes the index as a record directory changes and then re-offers every
// file it gated out, so an answer that is behind the disk is corrected then.
func (i *Index) Lookup(vendorSessionID string) Resolution {
	if linked, ok := i.links[vendorSessionID]; ok {
		return linked
	}
	if key, ok := i.originals[vendorSessionID]; ok {
		return Resolution{Original: vendorSessionID, Source: SourceAgentIDRecord, WorkspaceKey: key}
	}
	return Resolution{Original: vendorSessionID, Source: SourceUnrecorded}
}

// Resolve answers which book a transcript carrying vendorSessionID writes to.
//
// A MISS IS RE-CHECKED ON DISK ONCE PER REFRESH. The index is refreshed at every
// rescan and as the kernel reports a record directory, and a
// rotation's link file can land between two refreshes — in the exact window
// where the rotated transcript is first discovered. A lookup of the known path
// (the shim's own "resolve any transcript to its book with one stat instead of a
// scan") closes that window.
//
// IT IS AN IN-MEMORY LOOKUP ON THE READ PATH, which is what `unlinked` buys.
// `rekeyRotations` calls this for EVERY WATCHER BEFORE EVERY READ; re-globbing each
// miss made a steady-state sidecar spend a whole core on filepath.Glob for ids
// that were never going to resolve. A miss now costs one glob per refresh, and
// the refresh is the only event that can make yesterday's miss wrong.
func (i *Index) Resolve(vendorSessionID string) Resolution {
	if vendorSessionID == "" || i.stateDir == "" {
		return Resolution{Original: vendorSessionID, Source: SourceUnrecorded}
	}
	if linked, ok := i.links[vendorSessionID]; ok {
		return linked
	}
	if key, ok := i.originals[vendorSessionID]; ok {
		return Resolution{Original: vendorSessionID, Source: SourceAgentIDRecord, WorkspaceKey: key}
	}
	if i.unlinked[vendorSessionID] {
		return Resolution{Original: vendorSessionID, Source: SourceUnrecorded}
	}
	for _, path := range i.glob(filepath.Join(i.stateDir, "shim", "*", "vendor-id", vendorSessionID+".json")) {
		record, state := i.readLink(path)
		if state != recordRead {
			continue
		}
		// THE LINK ENTERS THE INDEX BY ITS DIRECTORY, never by itself: a record
		// only the maps held would go on answering after its file was removed.
		i.Reread(filepath.Dir(path))
		return Resolution{
			Original:     record.OriginalVendorSessionID,
			Source:       SourceVendorLink,
			WorkspaceKey: workspaceKeyOfLink(path),
		}
	}
	i.unlinked[vendorSessionID] = true
	return Resolution{Original: vendorSessionID, Source: SourceUnrecorded}
}

// RecheckLinks drops the remembered misses IF the shim's link directories have
// changed since the last look, and is the read path's whole answer to "has a
// rotation happened since I last looked".
//
// IT ASKS THE DIRECTORY, NOT THE FILES — the same shape the discovery change
// probe already uses, and for the same reason. A link file lands INSIDE
// `<state>/shim/<key>/vendor-id/`, so creating one moves that directory's stamp;
// one stat per workspace therefore answers for every id at once. That is a
// constant per read, against the ~2900 per-watcher globs a second that
// re-checking each miss cost.
//
// IT TAKES ITS OWN LOOK although the kernel reports the link directories,
// because it runs right before the transcripts are read: a link whose report is
// still on its way would otherwise be missed by that read, whose rows are
// written once and stay under the wrong book. It costs half a look, since the
// links are all it asks about.
//
// IT IS WHY THE NEGATIVE CACHE DOES NOT COST A GUARANTEE. "The link that appears
// mid-tail moves the book before the very next read" is a rule about a rotation
// while a transcript is being read, and this is the event that rule turns on —
// not the rescan cadence, which would have delayed it by a whole rescan.
func (i *Index) RecheckLinks() {
	if i.stateDir == "" {
		return
	}
	i.lookAtLinks()
}

// recordState is what reading one record file came to.
type recordState int

const (
	// recordRead: it was read and names what it must.
	recordRead recordState = iota
	// recordAbsent: there is no such file.
	recordAbsent
	// recordUnreadable: it is there and the process could not read it, which
	// says nothing about what it holds.
	recordUnreadable
	// recordUnusable: it was read and is no usable record.
	recordUnusable
)

// readLink reads and validates one vendor-session pointer file.
func (i *Index) readLink(path string) (record vendorLinkRecord, state recordState) {
	if state := i.readJSON(path, &record); state != recordRead {
		return record, state
	}
	if record.OriginalVendorSessionID == "" {
		i.malformed(path, "a vendor-session link names no original_vendor_session_id; booking a transcript under the empty id is worse than booking it under its own")
		return record, recordUnusable
	}
	if record.VendorSessionID == "" {
		// The file name IS the rotated id (vendorLinkPath), so a record that
		// omits the field is still usable — but it is a defect in the writer and
		// is stated as one rather than silently repaired.
		record.VendorSessionID = vendorIDOfLink(path)
		i.malformed(path, "a vendor-session link names no vendor_session_id; its file name is read as the rotated id instead")
	}
	return record, recordRead
}

// Globs is how many filepath.Glob calls the index has made, for the suites
// that pin the poll and rescan paths' cost.
func (i *Index) Globs() int { return i.globs }

// glob enumerates one shape under the state root. A glob error is a malformed
// PATTERN, which is this package's own bug, so it is stated at error rather
// than passed off as "no records".
func (i *Index) glob(pattern string) []string {
	i.globs++
	matches, err := filepath.Glob(pattern)
	if err != nil {
		i.log.With(logging.Context{Operation: "identity-refresh", Level: "error", Path: pattern}).Log(
			"the identity-record pattern is malformed, so no record matching it can be read: {cause}", logging.Values{"cause": err.Error()})
		return nil
	}
	return matches
}

// malformed states a record's defect ONCE for the life of the process. The same
// broken file is read by every refresh and by every direct lookup that globs
// over it, and a line per read would drown the log without adding a fact.
func (i *Index) malformed(path, what string) {
	if !i.firstDefect(path) {
		return
	}
	i.log.With(logging.Context{Operation: "identity-record", Level: "warn", Path: path}).Log(
		"ignoring an identity record: {what}", logging.Values{"what": what})
}

// firstDefect remembers that a record's defect is being stated, and reports
// whether it is the first time (warned).
func (i *Index) firstDefect(path string) bool {
	if i.warned[path] {
		return false
	}
	i.warned[path] = true
	return true
}

// readJSON reads one identity record. An ABSENT file is silent — the shim may
// be about to write it, and a glob's match can vanish between the readdir and
// the read — while an unreadable or unparseable one is stated, because a record
// that exists and cannot be read is the shape that silently splits a book.
func (i *Index) readJSON(path string, into any) recordState {
	raw, err := i.files.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return recordAbsent
		}
		if i.firstDefect(path) {
			i.log.With(logging.Context{Operation: "identity-record", Level: "warn", Path: path}).Log(
				"an identity record could not be read, so the conversation it names resolves through what was last read from it, or to no book when nothing was: {cause}", logging.Values{"cause": err.Error()})
		}
		return recordUnreadable
	}
	if err := json.Unmarshal(raw, into); err != nil {
		i.malformed(path, "it could not be parsed, so the conversation it names resolves to no book through it: "+err.Error())
		return recordUnusable
	}
	return recordRead
}

// workspaceKeyOfLink reads the workspace key out of a link file's path:
// <state>/shim/<workspace-key>/vendor-id/<vendor-id>.json.
func workspaceKeyOfLink(path string) string {
	return filepath.Base(filepath.Dir(filepath.Dir(path)))
}

// vendorIDOfLink reads the rotated vendor session id out of a link file's name.
func vendorIDOfLink(path string) string {
	return filepath.Base(path[:len(path)-len(filepath.Ext(path))])
}
