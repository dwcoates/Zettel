// Package recordlog is the one record writer of Zettel's standalone
// services (learn, the test service): every record a service writes goes
// through a Logger, as one JSON line in the record shape every Zettel
// runtime shares (timestamp, runtime, pid, level, verbosity, operation,
// message, site, template, context), so bin/logs.sh merges it with the
// others. Each service names its runtime once, at New.
//
// A record that says again what one written less than a minute ago said is
// counted instead of written (package repeats, docs/developer/logging-contract.md "Repeated
// records"); warnings and errors never are.
//
// Every record names its SITE (docs/developer/logging-contract.md "Log sites"): the key of
// the log call that wrote it, logsite.Key over the runtime, the function the
// call is written in and its template, and the template itself.
package recordlog

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	sharedlogging "zettel/logging"
	sched "zettel/logging/clock"
	"zettel/logging/logsite"
	"zettel/logging/repeats"
)

// template is a log message's template: a string constant, never a value
// built at run time. It is unexported so no other package can convert a
// run-time string to it; an untyped string constant converts implicitly.
//
// A template is the call's site summary and part of its key, so a dynamic
// value goes in the record's context under a name, and the template names it
// as {name}: "binding the {runtime} socket failed" with Context{"runtime":
// r}. A literal brace is written {{ or }}.
type template string

// Context is a record's structured fields.
type Context map[string]any

// Logger writes one service's records. Copies made by With share the output,
// so records from every copy are whole lines in one file.
type Logger struct {
	runtime string
	window  *sharedlogging.Window
	clock   func() time.Time
	pid     int
	base    Context
	// measuring names the fields that only measure (Measuring).
	measuring []string
	out       *output
}

// output is where every copy of a Logger writes.
type output struct {
	folder *repeats.Folder

	// mu is taken before the sink's own lock.
	mu   sync.Mutex
	sink io.Writer

	// terminalMu is a leaf: a refusal may be told under mu, under the sink's
	// lock, or under neither.
	terminalMu sync.Mutex
	terminal   io.Writer
}

// New builds a Logger writing RUNTIME's records to sink, with records below
// window's level dropped. terminal receives a record only when the sink
// refuses it, so a broken log file still leaves a trace on the service
// manager's stderr capture.
func New(runtime string, sink, terminal io.Writer, window *sharedlogging.Window, clock func() time.Time) *Logger {
	return newLogger(runtime, sink, terminal, window, clock, sched.System{})
}

func newLogger(runtime string, sink, terminal io.Writer, window *sharedlogging.Window, clock func() time.Time, scheduler sched.Scheduler) *Logger {
	if runtime == "" || sink == nil || terminal == nil || window == nil || clock == nil {
		panic("recordlog: no runtime, or a nil sink, terminal, window or clock")
	}
	l := &Logger{runtime: runtime, window: window, clock: clock, pid: os.Getpid(), base: Context{}, out: &output{sink: sink, terminal: terminal}}
	l.out.folder = repeats.New(repeats.Options{Write: l.writeCount, Now: clock, Scheduler: func() sched.Scheduler { return scheduler }})
	sharedlogging.BeforeRelease(sink, func(file io.Writer) error {
		l.out.folder.Flush(func(c repeats.Count) {
			line := l.countLine(c)
			if _, err := file.Write(line); err != nil {
				l.refused(line, err)
			}
		})
		return nil
	})
	return l
}

// Runtime is the runtime every record of this Logger names.
func (l *Logger) Runtime() string { return l.runtime }

// With returns a copy whose records all carry ctx's fields, beneath any the
// call itself supplies.
func (l *Logger) With(ctx Context) *Logger {
	copy := *l
	copy.base = maps.Clone(l.base)
	maps.Copy(copy.base, ctx)
	return &copy
}

// Measuring returns a copy whose records' fields NAMES only measure: a record
// that differs from an earlier one in nothing else repeats it, and the count
// says the least and greatest value each took. A field named here holds a
// number.
func (l *Logger) Measuring(names ...string) *Logger {
	copy := *l
	copy.measuring = append(slices.Clone(l.measuring), names...)
	return &copy
}

// Debug writes a debug record of MESSAGE, a constant template rendered from
// the record's fields (base and ctx merged).
func (l *Logger) Debug(operation string, message template, ctx Context) {
	l.write("debug", operation, string(message), logsite.Caller(), ctx)
}

// Info writes an info record.
func (l *Logger) Info(operation string, message template, ctx Context) {
	l.write("info", operation, string(message), logsite.Caller(), ctx)
}

// Warn writes a warn record.
func (l *Logger) Warn(operation string, message template, ctx Context) {
	l.write("warn", operation, string(message), logsite.Caller(), ctx)
}

// Error writes an error record.
func (l *Logger) Error(operation string, message template, ctx Context) {
	l.write("error", operation, string(message), logsite.Caller(), ctx)
}

// Log writes a LEVEL record of MESSAGE, keyed by the function that made it
// with logsite.Msg: the path of a helper that logs its caller's message (the
// level window's notes). A Message no Msg made names no call: it panics.
func (l *Logger) Log(level, operation string, message logsite.Message, ctx Context) {
	l.write(level, operation, message.Template(), message.Forwarded(), ctx)
}

type record struct {
	Timestamp string  `json:"timestamp"`
	Runtime   string  `json:"runtime"`
	PID       int     `json:"pid"`
	Level     string  `json:"level"`
	Verbosity string  `json:"verbosity"`
	Operation string  `json:"operation"`
	Message   string  `json:"message"`
	Site      string  `json:"site"`
	Template  string  `json:"template"`
	Context   Context `json:"context"`
}

// write records the call written as TEMPLATE in FUNCTION. A template naming
// a field the record does not hold, or one whose braces do not parse, is a
// defect of the call, which each module's static scan test exists to catch:
// it panics.
func (l *Logger) write(level, operation, template, function string, ctx Context) {
	if operation == "" {
		panic("recordlog: a record needs an operation")
	}
	allowed, ended := l.window.Allows(level)
	if ended != nil {
		l.Log("info", l.runtime+".logging.level-window", ended.Message(), Context(ended.Context()))
	}
	if !allowed {
		return
	}
	merged := maps.Clone(l.base)
	maps.Copy(merged, ctx)
	message := logsite.MustRender(operation, template, merged)
	at := l.clock()
	id := repeats.Identity{
		Runtime: l.runtime, PID: l.pid, Level: level, Verbosity: "normal", Operation: operation,
		Site: logsite.Key(l.runtime, function, template), Template: template,
	}
	ticket, verdict := l.out.folder.Admit(id, at, merged, l.measuring)
	if verdict == repeats.Counted {
		return
	}
	line := encode(id, at, message, merged)
	l.toSink(func(sink io.Writer) ([]byte, error) {
		_, err := sink.Write(line)
		return line, err
	}, func() { l.out.folder.Refused(ticket) })
}

// toSink is the ONE way the sink is written, but for the counts it asks for as it
// is let go of (BeforeRelease). WRITE has the sink under mu and answers the line
// it wrote. A line the sink refused goes to the terminal, and REFUSED runs. What
// came of a roll the write needed is recorded last, with no lock held.
func (l *Logger) toSink(write func(sink io.Writer) (line []byte, err error), refused func()) {
	l.out.mu.Lock()
	line, err := write(l.out.sink)
	l.out.mu.Unlock()
	if err != nil {
		l.refused(line, err)
		refused()
	}
	l.recordRolls()
}

// writeCount writes one count of repeated records (repeats.Options.Write).
func (l *Logger) writeCount(take func() (repeats.Count, bool)) {
	l.toSink(func(sink io.Writer) (line []byte, err error) {
		err = sharedlogging.WriteHeld(sink, func() []byte {
			if c, ok := take(); ok {
				line = l.countLine(c)
			}
			return line
		})
		return line, err
	}, func() {})
}

// recordRolls records what came of any roll the last write needed
// (sharedlogging.RollReport). No lock of the output is held.
func (l *Logger) recordRolls() {
	own := *l
	own.base, own.measuring = Context{}, nil
	for _, r := range sharedlogging.TakeRollReports(l.out.sink) {
		if r.Elsewhere {
			own.Info(l.runtime+".log.roll_elsewhere",
				"rolling or ageing the log {log} was left to another process at {step} (rolled: {rolled}, {size_bytes} bytes, cap {cap_bytes}): {cause}",
				Context{
					"log": r.Path, "step": r.Step, "rolled": r.Rolled, "size_bytes": r.Size, "cap_bytes": r.Cap, "cause": r.Cause.Error(),
				})
			continue
		}
		own.Error(l.runtime+".log.roll_failed",
			"a roll of the log {log} failed at {step} (rolled: {rolled}), so its {size_bytes} bytes stand against a cap of {cap_bytes}: {cause}",
			Context{
				"log": r.Path, "step": r.Step, "rolled": r.Rolled, "size_bytes": r.Size, "cap_bytes": r.Cap, "cause": r.Cause.Error(),
			})
	}
}

// refused leaves LINE, which the sink did not take, on the terminal.
func (l *Logger) refused(line []byte, cause error) {
	l.out.terminalMu.Lock()
	defer l.out.terminalMu.Unlock()
	fmt.Fprintf(l.out.terminal, "%s log sink refused a record (%v): %s", l.runtime, cause, line)
}

func (l *Logger) countLine(c repeats.Count) []byte {
	return encode(c.Identity, l.clock(), c.Message, c.Context)
}

// encode answers the record's line.
func encode(id repeats.Identity, at time.Time, message string, context Context) []byte {
	line, err := json.Marshal(record{
		Timestamp: sharedlogging.Timestamp(at), Runtime: id.Runtime, PID: id.PID,
		Level: id.Level, Verbosity: id.Verbosity, Operation: id.Operation, Message: message,
		Site: id.Site, Template: id.Template, Context: context,
	})
	if err != nil {
		panic(fmt.Sprintf("recordlog: encoding a record failed operation=%s: %v", id.Operation, err))
	}
	return append(line, '\n')
}

// Open opens RUNTIME's log at PATH: a size-capped rotating file, its level
// chosen by ZETTEL_LOG_LEVEL and sharedlogging.UntilEnvironment, records
// the file refuses written to TERMINAL. The selection's note, when it has
// one, is the first record. It answers the logger and the file's close.
func Open(runtime, path string, terminal io.Writer, getenv func(string) string, clock func() time.Time) (*Logger, func() error, error) {
	selection, err := sharedlogging.SelectLevel(getenv("ZETTEL_LOG_LEVEL"), getenv(sharedlogging.UntilEnvironment), clock())
	if err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, nil, err
	}
	// WARN AND ERROR RECORDS GO TO THEIR OWN FILE (warnings.go).
	file, err := sharedlogging.OpenRotatingPair(path, sharedlogging.DefaultCapBytes, sharedlogging.DefaultBackups)
	if err != nil {
		return nil, nil, err
	}
	log := New(runtime, file, terminal, sharedlogging.NewWindow(selection, clock), clock)
	if message, ok := selection.Note(); ok {
		log.Log("info", runtime+".logging.level-window", message, Context(selection.Context()))
	}
	return log, file.Close, nil
}
