package dlog

import (
	"errors"
	"io/fs"
	"os"
	"regexp"
	"time"
	"zettel/logging/logsite"

	"zettel/logging"
)

// The daemon's half of the retention rule (zettel/logging retention.go):
// every log file the daemon writes is removed once its last write is
// logging.DefaultRetention old.
//
// ONE PASS, HOURLY, AGES EVERYTHING THE DAEMON WRITES under the state root's
// logs directory:
//
//   - every sink the daemon holds open, by its own sink (sink.expire);
//   - the run log and the stdio log, by their own RotatingFiles;
//   - every daemon-written family nobody holds -- a closed workspace's
//     targets, an older instance's generations -- by logging.PruneDirectory.
//
// Emacs's own files in the same directory (`emacs.central.log` and its
// workspace targets, under the product's former name too) are NEVER touched
// here: Emacs opens them per write and holds no lock, so the shared lock the
// prune relies on cannot speak for them, and Emacs ages them itself
// (lisp/core.el). A target under the former name is no exception: Emacs still
// appends to whatever file in this directory a canonical link names
// (`zettel-workspace--emacs-log-owned-target-p').
const (
	// retentionFirst is how long after boot the first pass runs: past the
	// boot's own sink opens, and soon enough that a daemon restarted often
	// still ages its directory.
	retentionFirst = time.Minute
	// retentionEvery is the cadence after the first pass.
	retentionEvery = logging.DefaultExpireInterval
)

// daemonCentralLogFamily matches the base of every log family of the daemon's
// own: the run log, its warnings file and the stdio log.
var daemonCentralLogFamily = regexp.MustCompile(`^daemon\.(run(\.warn)?|stdio)\.log$`)

// isDaemonLogFamily answers whether base names a log family the daemon writes
// under the state root's logs directory: its own, or a workspace target of any
// shape such a target has had (ParseWorkspaceLogName).
func isDaemonLogFamily(base string) bool {
	if daemonCentralLogFamily.MatchString(base) {
		return true
	}
	_, ok := isDaemonWorkspaceLog(base)
	return ok
}

// retainedDir is one directory RetainDirectory added to the pass.
type retainedDir struct {
	dir   string
	owned func(base string) bool
}

// RetainDirectory implements Surfaces.
func (s *surfaces) RetainDirectory(dir string, owned func(base string) bool) {
	if owned == nil {
		panic("dlog: RetainDirectory with a nil owned predicate")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retained = append(s.retained, retainedDir{dir: dir, owned: owned})
}

// retentionPass is what one pass did, summed for its one record.
type retentionPass struct {
	sinksRolled   int
	shimsMarked   int
	removed       int
	held          int
	kept          int
	families      int
	failures      int
	runLogRolled  bool
	stdioRolled   bool
	stdioAdopted  bool
	stdioRejoined bool
	removedSample []string
}

// removedSampleSize bounds how many removed paths the pass record names.
const removedSampleSize = 10

func (p *retentionPass) noteRemoved(paths []string) {
	p.removed += len(paths)
	for _, path := range paths {
		if len(p.removedSample) < removedSampleSize {
			p.removedSample = append(p.removedSample, path)
		}
	}
}

// retainOnce runs one retention pass at now and records it.
func (s *surfaces) retainOnce(now time.Time) {
	// EVERY FILE THE PASS MAY REMOVE IS TALLIED FIRST (BindBeforePrune).
	s.runBeforePrune("retention")
	var pass retentionPass
	s.retainSinks(now, &pass)

	for _, file := range []*logging.RotatingFile{s.runLog.file, s.runLog.warnings} {
		if result, err := file.Expire(now); err != nil {
			s.retentionFailed(&pass, logsite.Msg("the run log could not be aged"), Context{"log": file.Path(), "cause": err.Error()})
		} else {
			pass.runLogRolled = pass.runLogRolled || result.RolledCurrent
			pass.noteRemoved(result.Removed)
		}
	}

	s.mu.Lock()
	stdio := s.stdio
	s.mu.Unlock()
	if stdio != nil {
		pass.stdioAdopted = true
		retainStdio(s, stdio, now, &pass)
	}

	s.mu.Lock()
	dirs := append([]retainedDir{{dir: s.logsDir, owned: isDaemonLogFamily}}, s.retained...)
	s.mu.Unlock()
	for _, d := range dirs {
		s.pruneDirectory(d, now, &pass)
	}

	s.Global().Info("daemon.dlog.retention_pass", "aged every log the daemon writes", Context{
		"logs_dir":       s.logsDir,
		"directories":    len(dirs),
		"retention":      logging.DefaultRetention.String(),
		"sinks_rolled":   pass.sinksRolled,
		"shims_marked":   pass.shimsMarked,
		"run_log_rolled": pass.runLogRolled,
		"stdio_adopted":  pass.stdioAdopted,
		"stdio_rolled":   pass.stdioRolled,
		"stdio_rejoined": pass.stdioRejoined,
		"families":       pass.families,
		"held":           pass.held,
		"kept":           pass.kept,
		"removed":        pass.removed,
		"removed_sample": pass.removedSample,
		"failures":       pass.failures,
	})
}

// pruneDirectory prunes one directory's unheld families. The logs directory
// always exists (the run log lives in it); a registered directory may not
// exist yet, which leaves nothing to prune.
func (s *surfaces) pruneDirectory(d retainedDir, now time.Time, pass *retentionPass) {
	if _, err := os.Stat(d.dir); errors.Is(err, fs.ErrNotExist) {
		s.Global().Debug("daemon.dlog.retention_dir_absent", "a retained log directory does not exist yet, so it has nothing to prune", Context{
			"logs_dir": d.dir,
		})
		return
	}
	report, err := logging.PruneDirectory(d.dir, now, logging.DefaultRetention, d.owned)
	pass.families += report.Families
	pass.held += len(report.Held)
	pass.kept += report.Kept
	pass.noteRemoved(report.Removed)
	if err != nil {
		s.retentionFailed(pass, logsite.Msg("a logs directory could not be fully pruned"), Context{
			"logs_dir": d.dir, "removed": len(report.Removed), "cause": err.Error(),
		})
	}
}

// retentionFailed counts one failure of the pass and records it in the run log.
func (s *surfaces) retentionFailed(pass *retentionPass, message logsite.Message, ctx Context) {
	pass.failures++
	s.Global().Log(LevelError, "daemon.dlog.retention_failed", message, ctx)
}

// retainSinks ages every sink the daemon holds open.
func (s *surfaces) retainSinks(now time.Time, pass *retentionPass) {
	for _, e := range s.openSinks() {
		out, err := e.sk.expire(now)
		pass.noteRemoved(out.removed)
		if out.rolled {
			pass.sinksRolled++
		}
		if out.marked {
			pass.shimsMarked++
		}
		if err == nil {
			continue
		}
		pass.failures++
		if errors.Is(err, ErrPoisoned) {
			s.reportSinkFailure(e.ws, e.name, err)
			continue
		}
		s.WorkspaceOrCentral(e.ws.dir).Error("daemon.dlog.retention_failed", "a workspace log sink could not be aged", Context{
			"sink": e.name + ".log", "target": e.sk.target, "cause": err.Error(),
		})
	}
}

// retainStdio ages the stdio log the daemon took over at boot.
func retainStdio(s *surfaces, stdio *stdioLog, now time.Time, pass *retentionPass) {
	result, err := stdio.maintain(now)
	pass.stdioRolled = result.rolled
	pass.stdioRejoined = result.rejoined
	pass.noteRemoved(result.removed)
	if errors.Is(err, errStdioBusy) {
		s.Global().Info("daemon.dlog.stdio_busy", "another daemon is maintaining the stdio log, so this pass leaves it to that one", Context{"log": stdio.path})
		return
	}
	if err != nil {
		s.retentionFailed(pass, logsite.Msg("the stdio log could not be aged"), Context{"log": stdio.path, "cause": err.Error()})
	}
}
