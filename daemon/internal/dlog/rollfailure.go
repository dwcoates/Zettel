package dlog

// rollfailure.go -- HOW A ROLL THAT DID NOT FINISH IS RECORDED. The file it
// failed on goes on taking records (zettel/logging roll.go), so nothing else
// says that it happened: one ERROR record for each attempt.

import (
	"fmt"

	"zettel/logging"
)

// reportRollFailure records a failed roll of ws's sink NAME in the workspace's
// own daemon log.
func (s *surfaces) reportRollFailure(ws *workspaceSinks, name string, f logging.RollFailure) {
	base := Context{KeyWorkspaceDir: ws.dir, KeyWorkspaceID: ws.id, KeyWorkspaceDirHash: ws.dirHash}
	_, err := s.daemonErrorSink(ws)
	if err != nil {
		s.Global().With(base).Error("daemon.dlog.roll_failed",
			"a roll of the log {log} failed at {step} (rolled: {rolled}), and its workspace has no log to say so in ({unroutable}): {cause}",
			merge(Context(f.Fields()), Context{"sink": name + ".log", "unroutable": err.Error()}))
		return
	}
	log := &logger{s: s, dest: workspaceDest{s: s, dir: ws.dir, name: "daemon"}, runtime: RuntimeDaemon, base: base}
	log.Error("daemon.dlog.roll_failed",
		"a roll of the workspace log {log} failed at {step} (rolled: {rolled}), so {size_bytes} bytes are in a file capped at {cap_bytes}: {cause}",
		merge(Context(f.Fields()), Context{"sink": name + ".log"}))
}

// reportRunLogRollFailure records a failed roll of the run log or of its
// warnings file.
func (s *surfaces) reportRunLogRollFailure(f logging.RollFailure) {
	s.Global().Error("daemon.dlog.roll_failed",
		"a roll of the run log {log} failed at {step} (rolled: {rolled}), so {size_bytes} bytes are in a file capped at {cap_bytes}: {cause}", Context(f.Fields()))
}

// expiryFailure adds to ctx what an expiry's err says: its cause, and the
// failed roll in it when there is one.
func expiryFailure(err error, ctx Context) Context {
	if f, ok := logging.AsRollFailure(err); ok {
		ctx = merge(ctx, Context(f.Fields()))
	}
	return merge(ctx, Context{"cause": err.Error()})
}

// neverWrittenStdio is the stdio log's report. Every byte of that log comes
// through fds 1 and 2, and only an explicit Roll rolls it, so no write of it can
// meet a failed one.
func neverWrittenStdio(f logging.RollFailure) {
	panic(fmt.Sprintf("dlog: a write rolled the stdio log, which nothing writes through its RotatingFile: %v", &f))
}
