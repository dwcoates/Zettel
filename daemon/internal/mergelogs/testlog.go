package mergelogs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"zettel/daemon/internal/stateroot"
	"zettel/logging"
)

// This file is a merge's TEST LOG as a link: the token the tests tab serves,
// the label it draws, and the resolution OpenInEditor makes of a token handed
// back.
//
// THE TOKEN IS DERIVED, NOT REMEMBERED. It spells the merge's lease and the
// tests round, which is exactly what names the log file under the state root,
// so a daemon that restarted -- or a successor that took over -- resolves a
// token the bubble served before it, for as long as the log is there. A token
// is resolved FOR ONE WORKSPACE: the FEED THAT DRAWS ITS MERGE'S BUBBLE. The
// lease's durable ledger names the workspace that ran the merge, whose own
// feed draws its bubble, so every link the daemon drew opens from where it was
// drawn, and a token cannot open a log whose bubble the asking feed does not
// hold.

// mergeLogsDir is where every log the queue writes lives, under the state
// root.
const mergeLogsDir = "merge-logs"

// LogsDir is the directory every log the queue writes lives in, under the
// state root stateDir: each gate run's output, each script hook round's, and
// each released deploy hook's. The daemon's log retention pass prunes it
// (dlog.Surfaces.RetainDirectory) by IsLog.
func LogsDir(stateDir string) string { return filepath.Join(stateDir, mergeLogsDir) }

// logName matches the basename of every log the queue writes: a tests round's
// and its events (testLog), a script hook round's (hookLogName), a released
// deploy hook's (releaseLogName), a queue_drained script's (runDrainedScript),
// a creation or finish script hook's (LifecycleLogPath), a handover check's
// (HandoverLogPath), a rule check's run
// (kept on disk from before 2026-12-01, when an agent's merge ran its rule
// suites before admission), and a check's file (checkLogPath; the files named
// before 2026-12-23 name no repository).
var logName = regexp.MustCompile(`^(?:[0-9a-f]+-(?:tests|pre_deploy|deploy|post_deploy)-[0-9]+|[0-9a-f]+-tests-[0-9]+-events|[0-9a-f]+-handover-[0-9a-f]+|release-[0-9]+|(?:deploy_check|production_check|production_run)-(?:[0-9a-f]+-)?[0-9]+|(?:queue_drained|creation|finish|rule_check)-[0-9]+-[0-9]+)\.log$`)

// IsLog answers whether base names a log the queue writes.
func IsLog(base string) bool { return logName.MatchString(base) }

// CreateLog creates (or truncates) one of the queue's logs, its directory
// first, under the shared lock the log retention pass honors, so a log is
// never pruned while it is being written.
func CreateLog(path string) (*os.File, error) {
	if err := stateroot.MkdirBelow(filepath.Dir(filepath.Dir(path)), filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("merge: creating the log directory %s: %w", filepath.Dir(path), err)
	}
	file, err := logging.CreateLocked(path)
	if err != nil {
		return nil, fmt.Errorf("merge: creating the log %s: %w", path, err)
	}
	return file, nil
}

// OpenLogAt opens the log at PATH to write from offset AT: what it holds past
// AT is dropped and what comes before is kept, so a gate's later phase, or a
// later gate of the same run, adds to the run's one log, and a run of a phase
// that starts again replaces only that phase's own output.
func OpenLogAt(path string, at int64) (*os.File, error) {
	if err := stateroot.MkdirBelow(filepath.Dir(filepath.Dir(path)), filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("merge: creating the log directory %s: %w", filepath.Dir(path), err)
	}
	file, err := logging.AppendLocked(path)
	if err != nil {
		return nil, fmt.Errorf("merge: opening the log %s: %w", path, err)
	}
	info, err := file.Stat()
	if err == nil && info.Size() > at {
		err = file.Truncate(at)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("merge: cutting the log %s back to %d bytes: %w", path, at, err), file.Close())
	}
	return file, nil
}

// WriteLog writes one of the queue's logs whole, at once.
func WriteLog(path, body string) error { return WriteLogAt(path, 0, body) }

// WriteLogAt writes BODY as what one of the queue's logs holds from offset AT
// on (openLogAt), at once.
func WriteLogAt(path string, at int64, body string) error {
	file, err := OpenLogAt(path, at)
	if err != nil {
		return err
	}
	if _, err := file.WriteString(body); err != nil {
		return errors.Join(fmt.Errorf("merge: writing the log %s: %w", path, err), file.Close())
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("merge: writing the log %s: %w", path, err)
	}
	return nil
}
