package dlog

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"zettel/logging"
)

// DiscardedLog is one log file DiscardWorkspace removed.
type DiscardedLog struct {
	Path  string
	Bytes int64
}

// DiscardReport is what one DiscardWorkspace did.
type DiscardReport struct {
	// Removed are the log files removed, or under judgeOnly that would be.
	Removed []DiscardedLog
	// Held are the files skipped because a writer outside this daemon (a
	// shim that inherited its descriptor) still holds them.
	Held []string
	// Links are the canonical links removed with the targets they named, or
	// under judgeOnly that would be.
	Links []string
	// Untallied says files were removed with no log site tally bound to this
	// process (BindBeforePrune), so whatever the daemon's own last pass had not
	// read of them is missing from the tally.
	Untallied bool
}

// workspaceLogFamily answers whether a base names a daemon-written log family
// of the workspace id: its targets and their warnings files.
func workspaceLogFamily(id string) func(base string) bool {
	return func(base string) bool {
		name, ok := isDaemonWorkspaceLog(base)
		return ok && name.WorkspaceID == id
	}
}

// pairedSinkNames are SinkNames, each followed by its warnings twin: every
// sink a workspace has a canonical link and a remembered target for.
func pairedSinkNames() []string {
	names := make([]string, 0, 2*len(SinkNames))
	for _, name := range SinkNames {
		names = append(names, name, logging.WarningsSink(name))
	}
	return names
}

// DiscardWorkspace implements Surfaces.
//
// THE REMOVAL RUNS IN THE WORKSPACE'S TURN (turns.go), which every open of a
// sink of the workspace holds, so no sink of it is opened between its files being
// removed and the canonical links being read: a link removed here is one that
// named a file removed here, never one a concurrent open had just re-pointed.
// Other workspaces go on opening theirs.
//
// THE DAEMON'S OWN DESCRIPTORS ARE RELEASED FIRST, under judgeOnly too: the
// lock probe that proves nobody else holds a family is then the removal's own,
// so a judgement reports exactly what a removal would take. Releasing them
// costs nothing: the workspace's next record opens its sink afresh.
//
// EMACS'S OWN FILES (its `emacs` targets) ARE NOT TOUCHED: Emacs
// opens them per write and holds no lock, so nothing can prove them unheld,
// so they are never the daemon's to remove (docs/developer/logging-contract.md "Retention").
//
// NO TALLY NEED BE BOUND, unlike the hourly pass's prune (tallied): the storage
// sweep discards from zettel-resources, which binds none. The report says so
// (Untallied).
func (s *surfaces) DiscardWorkspace(dir, id string, judgeOnly bool) (DiscardReport, error) {
	if id == "" {
		return DiscardReport{}, errors.New("discard a workspace's logs: no workspace id was given")
	}
	released, errs, err := s.releaseWorkspace(id)
	if err != nil {
		return DiscardReport{}, err
	}
	for _, ws := range released {
		s.recordSinkRolls(ws)
	}
	// THE BOUND TALLY RUNS BEFORE THE DISCARD REMOVES ANYTHING
	// (BindBeforePrune), after this process's own sinks of it closed, so
	// nothing it writes is left untallied, and with no lock held, since the
	// tally logs.
	isTallied := false
	if !judgeOnly {
		_, isTallied = s.runBeforePrune("discard")
	}
	end := s.take(&s.idTurns, id)
	defer end()
	if s.isClosed() {
		return DiscardReport{}, errSurfacesClosed
	}

	pruned, err := logging.RemoveFamilies(s.logsDir, workspaceLogFamily(id), judgeOnly)
	if err != nil {
		errs = append(errs, fmt.Errorf("discard workspace %s's logs: %w", id, err))
	}
	report := DiscardReport{Held: pruned.Held, Untallied: !judgeOnly && !isTallied && len(pruned.Removed) > 0}
	gone := make(map[string]bool, len(pruned.Removed))
	for _, path := range pruned.Removed {
		report.Removed = append(report.Removed, DiscardedLog{Path: path, Bytes: pruned.Sizes[path]})
		gone[path] = true
	}

	// A CANONICAL LINK GOES WITH THE TARGET IT NAMED. The log reader takes a
	// link naming nothing for a lost log unless the link is older than the
	// writers' retention (tools/diagnose/logs-reader.go linkAgedOut); a workspace with no
	// link for a runtime never wrote that log, which is what is now true.
	for _, name := range pairedSinkNames() {
		link := filepath.Join(dir, linkDirRel, name+".log")
		dest, err := os.Readlink(link)
		switch {
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.EINVAL), errors.Is(err, syscall.ENOTDIR):
			continue
		case err != nil:
			errs = append(errs, fmt.Errorf("discard workspace %s's logs: read the canonical link %q: %w", id, link, err))
			continue
		case !gone[dest]:
			continue
		}
		if !judgeOnly {
			if err := os.Remove(link); err != nil {
				errs = append(errs, fmt.Errorf("discard workspace %s's logs: remove the canonical link %q: %w", id, link, err))
				continue
			}
		}
		report.Links = append(report.Links, link)
	}
	return report, errors.Join(errs...)
}

// releaseWorkspace closes every sink this daemon holds open for the workspace
// with the minted id ID and forgets its targets. It answers the entries it let go
// of, whose rolls the caller records (recordSinkRolls), and the sinks that could
// not be released.
func (s *surfaces) releaseWorkspace(id string) (released []*workspaceSinks, errs []error, err error) {
	end := s.take(&s.idTurns, id)
	defer end()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, nil, errSurfacesClosed
	}
	for key, ws := range s.workspaces {
		if ws.id == id {
			delete(s.workspaces, key)
			released = append(released, ws)
		}
	}
	for _, name := range pairedSinkNames() {
		delete(s.targets, id+"/"+name)
	}
	s.mu.Unlock()
	for _, ws := range released {
		if err := closeWorkspace(ws); err != nil {
			errs = append(errs, fmt.Errorf("discard workspace %s's logs: release its open sinks: %w", id, err))
		}
	}
	return released, errs, nil
}
