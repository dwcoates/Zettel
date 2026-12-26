package dlog

// rollfailure.go -- WHAT A ROLL THAT DID NOT GO AS A ROLL DOES LEAVES TO RECORD.
// The file it stopped on goes on taking records (zettel/logging roll.go) and
// keeps a report. Whoever wrote to a file, aged it or closed it takes its reports,
// holding no lock, and records them on its own goroutine.

import (
	"zettel/logging"
)

// rollKeeper is a log that keeps reports of its rolls.
type rollKeeper interface {
	takeRolls() []logging.RollReport
}

// globalLog is one RotatingFile that belongs to no workspace.
type globalLog struct{ file *logging.RotatingFile }

func (g globalLog) takeRolls() []logging.RollReport { return g.file.TakeRollReports() }

// recordRolls records every report log keeps, and answers how many of them are
// failures. A workspace sink's go to that workspace's own daemon log, and any
// other's to the run log. The caller holds none of the package's locks, but for
// a log of no workspace, whose records take none of them.
func (s *surfaces) recordRolls(log rollKeeper) int {
	failures := 0
	for _, r := range log.takeRolls() {
		if r.Elsewhere {
			s.rollLogger(log).Info("daemon.dlog.roll_elsewhere",
				"rolling or ageing the log {log} was left to another process at {step} (rolled: {rolled}, {size_bytes} bytes, cap {cap_bytes}): {cause}",
				Context{
					"log": r.Path, "step": r.Step, "rolled": r.Rolled, "size_bytes": r.Size, "cap_bytes": r.Cap, "cause": r.Cause.Error(),
				})
			continue
		}
		failures++
		s.rollLogger(log).Error("daemon.dlog.roll_failed",
			"a roll of the log {log} failed at {step} (rolled: {rolled}), so its {size_bytes} bytes stand against a cap of {cap_bytes}: {cause}",
			Context{
				"log": r.Path, "step": r.Step, "rolled": r.Rolled, "size_bytes": r.Size, "cap_bytes": r.Cap, "cause": r.Cause.Error(),
			})
	}
	return failures
}

// letGo closes the sinks of ws, which is out of the surfaces' map, and records
// what they kept of their rolls. The caller holds none of the package's locks.
func (s *surfaces) letGo(ws *workspaceSinks) error {
	err := closeWorkspace(ws)
	s.recordSinkRolls(ws)
	return err
}

// recordSinkRolls is recordRolls for every sink of ws.
func (s *surfaces) recordSinkRolls(ws *workspaceSinks) {
	for _, sk := range ws.sinks {
		s.recordRolls(sk)
	}
}

// rollLogger answers the logger of the records of log's rolls.
func (s *surfaces) rollLogger(log rollKeeper) Logger {
	sk, ok := log.(*sink)
	if !ok {
		return s.Global()
	}
	return &logger{s: s, dest: openDaemonLog{s: s, dir: sk.workspaceDir}, runtime: RuntimeDaemon, base: Context{
		KeyWorkspaceDir: sk.workspaceDir, KeyWorkspaceID: sk.workspaceID, KeyWorkspaceDirHash: sk.dirHash, "sink": sk.name + ".log",
	}}
}

// openDaemonLog is the daemon log of the workspace keyed DIR while it is open,
// and the run log when it is not. It never opens one: what is recorded here may
// be about a workspace whose logs were just closed or discarded.
type openDaemonLog struct {
	s   *surfaces
	dir string
}

func (d openDaemonLog) open(level string) lineFile {
	d.s.mu.Lock()
	defer d.s.mu.Unlock()
	if ws, ok := d.s.workspaces[d.dir]; ok {
		if sk, ok := ws.sinks[sinkFor("daemon", level)]; ok {
			return sk
		}
	}
	return d.s.runLog.open(level)
}
