package dlog

import (
	"os"
	"slices"
	"strings"
	"time"

	"zettel/logging/logsite"
)

// destination is one durable sink a logger writes to: a workspace sink or the
// run log. Both are authoritative and synchronous. open answers the file a
// record at LEVEL lands in: a warn or error record goes only to the warnings
// file (sinkFor). It is asked once for each record, and again for one whose
// file closed under it (reopening).
type destination interface {
	open(level string) lineFile
}

// logger is the Logger implementation. It holds the destination its records
// belong to, so routing is decided once when the logger is obtained rather
// than per record — which is what makes "failing to resolve the workspace is
// an invariant violation" enforceable: a workspace logger that could not be
// built is never handed out, and there is no code path from a workspace record
// to the global sink.
type logger struct {
	s       *surfaces
	dest    destination
	runtime string
	base    Context
	// measuring names the context fields that only measure (Measuring).
	measuring []string
}

// Debug implements Logger.
func (l *logger) Debug(operation string, message template, ctx Context) {
	l.emit(time.Time{}, LevelDebug, operation, string(message), logsite.Caller(), ctx)
}

// Info implements Logger.
func (l *logger) Info(operation string, message template, ctx Context) {
	l.emit(time.Time{}, LevelInfo, operation, string(message), logsite.Caller(), ctx)
}

// Warn implements Logger.
func (l *logger) Warn(operation string, message template, ctx Context) {
	l.emit(time.Time{}, LevelWarn, operation, string(message), logsite.Caller(), ctx)
}

// Error implements Logger.
func (l *logger) Error(operation string, message template, ctx Context) {
	l.emit(time.Time{}, LevelError, operation, string(message), logsite.Caller(), ctx)
}

// Log implements Logger.
func (l *logger) Log(level, operation string, message logsite.Message, ctx Context) {
	l.emit(time.Time{}, level, operation, message.Template(), message.Forwarded(), ctx)
}

// With implements Logger.
func (l *logger) With(ctx Context) Logger {
	derived := *l
	derived.base = merge(l.base, ctx)
	return &derived
}

// Measuring implements Logger.
func (l *logger) Measuring(names ...string) Logger {
	derived := *l
	derived.measuring = append(slices.Clone(l.measuring), names...)
	return &derived
}

// logAt implements Logger.
func (l *logger) logAt(at time.Time, level, operation, template, function string, ctx Context) {
	l.emit(at, level, operation, template, function, ctx)
}

// emit renders one record of the call written as TEMPLATE in FUNCTION and
// delivers it, unless it repeats one written a moment ago (folding.go). It is
// stamped AT, or now when AT is zero.
func (l *logger) emit(at time.Time, level, operation, template, function string, ctx Context) {
	if !l.s.admits(level) {
		return
	}
	merged := stamp(l.base, ctx)
	message := logsite.MustRender(operation, template, merged)
	id, rest := identify(l.runtime, level, operation, template, function, merged, l.s.pid)
	if at.IsZero() {
		at = l.s.now()
	}
	var line []byte
	err := l.s.reopening(func() (lineFile, error) {
		file := l.dest.open(level)
		var err error
		line, err = land(file, id, at, message, rest, l.measuring)
		return file, err
	})
	if line == nil {
		return
	}
	if err != nil {
		l.s.emergency(l.runtime, err, line)
	}
	// The durable write is made before the mirror's and never waits on it.
	if status := l.s.mirror.enqueue(level, line); !status.ok() {
		l.reportMirror(status)
	}
	l.s.count(l.runtime, level, operation)
}

// reportMirror records a degraded terminal mirror durably and only durably: a
// mirror that just failed or dropped is the wrong place to send the news, and
// re-mirroring it would recurse.
func (l *logger) reportMirror(status mirrorStatus) {
	if !l.s.admits(LevelWarn) {
		return
	}
	ctx := Context{"dropped_records": status.Dropped}
	if status.Failure != nil {
		ctx["cause"] = status.Failure.Error()
	}
	rec := newSiteRecord(l.s.now(), l.runtime, LevelWarn,
		"daemon.dlog.terminal_mirror_degraded",
		logsite.Msg("the terminal mirror dropped records or failed to write; durable records are unaffected"),
		merge(l.base, ctx), l.s.pid)
	line := rec.marshal()
	err := l.s.reopening(func() (lineFile, error) {
		file := l.dest.open(rec.Level)
		return file, file.write(line)
	})
	if err != nil {
		l.s.emergency(l.runtime, err, line)
	}
}

// emergency is the one permitted exception to "every record goes to its
// durable sink": the canonical sink cannot record its own failure, so the
// failure and the record it could not persist go to stderr.
//
// IT IS ITSELF A RECORD, on ONE line. It used to be two lines of prose --
// "LOG SINK FAILURE: <cause>" and "unpersisted record: <the json>" -- and
// every reader in the system parses a log line as a record, so the LAST
// RESORT was the one output nothing could read: 24 unparseable lines in the
// 2026-09-13 sweep, each carrying a real record nobody could group, level or
// attribute. The record it could not persist travels whole, as a string in
// `unpersisted_record`, so nothing of it is lost.
func (s *surfaces) emergency(runtime string, cause error, line []byte) {
	ctx := Context{"cause": cause.Error()}
	if len(line) > 0 {
		ctx["unpersisted_record"] = strings.TrimSuffix(string(line), "\n")
	}
	rec := newSiteRecord(s.now(), runtime, LevelError,
		"daemon.dlog.sink_failure",
		logsite.Msg("the durable sink refused a record; it is echoed here because its own sink cannot carry the news"),
		ctx, s.pid)
	_, _ = os.Stderr.Write(rec.marshal())
}
