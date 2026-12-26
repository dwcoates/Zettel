package recordlog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	sharedlogging "zettel/logging"
	"zettel/logging/clock/clocktest"
	"zettel/logging/logsite"
	"zettel/logging/repeats"
	"zettel/logging/rolltest"
)

func fixedClock() time.Time { return time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC) }

func decode(t *testing.T, line string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(line), &out); err != nil {
		t.Fatalf("record is not JSON: %v: %q", err, line)
	}
	return out
}

func TestRecordShape(t *testing.T) {
	// Arrange
	var sink, terminal bytes.Buffer
	log := New("learn", &sink, &terminal, sharedlogging.FixedWindow(sharedlogging.LevelDebug), fixedClock).With(Context{"thread": "t1"})

	// Act
	log.Error("learn.exchange.begin", "the write failed", Context{"cause": "disk full"})

	// Assert
	rec := decode(t, strings.TrimSpace(sink.String()))
	for key, want := range map[string]any{"runtime": "learn", "level": "error", "verbosity": "normal", "operation": "learn.exchange.begin", "message": "the write failed"} {
		if rec[key] != want {
			t.Errorf("%s = %v, want %v", key, rec[key], want)
		}
	}
	ctx := rec["context"].(map[string]any)
	if ctx["thread"] != "t1" || ctx["cause"] != "disk full" {
		t.Errorf("context = %v, want the base and the call's fields merged", ctx)
	}
	if terminal.Len() != 0 {
		t.Errorf("terminal got %q, want nothing while the sink accepts", terminal.String())
	}
}

func TestLevelWindowDropsBelowThreshold(t *testing.T) {
	// Arrange
	var sink, terminal bytes.Buffer
	log := New("learn", &sink, &terminal, sharedlogging.FixedWindow(sharedlogging.LevelInfo), fixedClock)

	// Act
	log.Debug("learn.test", "dropped", nil)

	// Assert
	if sink.Len() != 0 {
		t.Errorf("sink got %q, want a debug record dropped at info", sink.String())
	}
}

type refusingWriter struct{}

func (refusingWriter) Write([]byte) (int, error) { return 0, errors.New("read-only file system") }

func TestRefusingSinkFallsToTerminal(t *testing.T) {
	// Arrange
	var terminal bytes.Buffer
	log := New("learn", refusingWriter{}, &terminal, sharedlogging.FixedWindow(sharedlogging.LevelDebug), fixedClock)

	// Act
	log.Warn("learn.test", "kept", nil)

	// Assert
	if !strings.Contains(terminal.String(), "read-only file system") || !strings.Contains(terminal.String(), `"message":"kept"`) {
		t.Errorf("terminal = %q, want the refusal and the record", terminal.String())
	}
}

func TestWithDoesNotLeakIntoParent(t *testing.T) {
	// Arrange
	var sink, terminal bytes.Buffer
	parent := New("learn", &sink, &terminal, sharedlogging.FixedWindow(sharedlogging.LevelDebug), fixedClock)
	_ = parent.With(Context{"child": true})

	// Act
	parent.Info("learn.test", "parent", nil)

	// Assert
	ctx := decode(t, strings.TrimSpace(sink.String()))["context"].(map[string]any)
	if _, leaked := ctx["child"]; leaked {
		t.Errorf("parent record carries the child's field: %v", ctx)
	}
}

func TestEmptyOperationPanics(t *testing.T) {
	// Arrange
	var sink, terminal bytes.Buffer
	log := New("learn", &sink, &terminal, sharedlogging.FixedWindow(sharedlogging.LevelDebug), fixedClock)
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("an empty operation did not panic")
		}
	}()

	// Act
	log.Info("", "no operation", nil)
}

func TestEveryRecordNamesTheRuntimeItWasMadeFor(t *testing.T) {
	tests := []struct {
		name    string
		runtime string
	}{
		{name: "learn", runtime: "learn"},
		{name: "the test service", runtime: "tests"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var sink, terminal bytes.Buffer
			log := New(tt.runtime, &sink, &terminal, sharedlogging.FixedWindow(sharedlogging.LevelDebug), fixedClock)

			// Act
			log.Info(tt.runtime+".test", "said", nil)

			// Assert
			if rec := decode(t, strings.TrimSpace(sink.String())); rec["runtime"] != tt.runtime {
				t.Fatalf("runtime = %v, want %q", rec["runtime"], tt.runtime)
			}
		})
	}
}

func TestANewLoggerNamingNoRuntimeIsRefused(t *testing.T) {
	// Arrange
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("New with no runtime did not panic")
		}
	}()

	// Act
	New("", &bytes.Buffer{}, &bytes.Buffer{}, sharedlogging.FixedWindow(sharedlogging.LevelDebug), fixedClock)
}

func TestOpenWritesToARotatingFileAtTheChosenLevel(t *testing.T) {
	tests := []struct {
		name      string
		level     string
		until     string
		wantDebug bool
	}{
		{name: "the default level drops a debug record", level: ""},
		{name: "a debug level with an end keeps it", level: "debug", until: fmt.Sprint(fixedClock().Add(time.Minute).Unix()), wantDebug: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "log", "tests.log")
			getenv := func(name string) string {
				switch name {
				case "ZETTEL_LOG_LEVEL":
					return tt.level
				case sharedlogging.UntilEnvironment:
					return tt.until
				}
				return ""
			}

			// Act
			log, closeFile, err := Open("tests", path, &bytes.Buffer{}, getenv, fixedClock)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			log.Debug("tests.test", "a debug record", nil)
			log.Info("tests.test", "an info record", nil)
			if err := closeFile(); err != nil {
				t.Fatal(err)
			}

			// Assert
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), "an info record") || strings.Contains(string(body), "a debug record") != tt.wantDebug {
				t.Fatalf("log = %q, want the info record and the debug record %v", body, tt.wantDebug)
			}
		})
	}
}

func TestOpenRefusesALevelItCannotRead(t *testing.T) {
	// Arrange
	getenv := func(name string) string {
		if name == "ZETTEL_LOG_LEVEL" {
			return "loud"
		}
		return ""
	}

	// Act
	_, _, err := Open("tests", filepath.Join(t.TempDir(), "tests.log"), &bytes.Buffer{}, getenv, fixedClock)

	// Assert
	if err == nil {
		t.Fatal("Open accepted a level it cannot read")
	}
}

func TestOpenWritesAWarningOnlyToTheWarningsFile(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "log", "tests.log")
	log, closeFile, err := Open("tests", path, &bytes.Buffer{}, func(string) string { return "" }, fixedClock)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Act
	log.Warn("tests.warning", "a warning", nil)
	log.Error("tests.error", "an error", nil)
	log.Info("tests.info", "an info record", nil)
	if err := closeFile(); err != nil {
		t.Fatal(err)
	}

	// Assert
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	warnings, err := os.ReadFile(sharedlogging.WarningsPath(path))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "tests.warning") || strings.Contains(string(body), "tests.error") || !strings.Contains(string(body), "tests.info") {
		t.Fatalf("log = %q, want only the info record", body)
	}
	if !strings.Contains(string(warnings), "tests.warning") || !strings.Contains(string(warnings), "tests.error") || strings.Contains(string(warnings), "tests.info") {
		t.Fatalf("warnings = %q, want the warning and the error alone", warnings)
	}
}

// forwardedNote is a helper's message, made here so its records are keyed by
// this function rather than by the test that logs it.
func forwardedNote() logsite.Message { return logsite.Msg("a forwarded note about {subject}") }

func TestEveryRecordNamesItsSiteAndTemplate(t *testing.T) {
	const testFunction = "zettel/logging/recordlog.TestEveryRecordNamesItsSiteAndTemplate"
	tests := []struct {
		name         string
		log          func(l *Logger)
		wantFunction string
		wantTemplate string
		wantMessage  string
	}{
		{
			name:         "a level method is keyed by its caller",
			log:          func(l *Logger) { l.Info("learn.test", "served {node}", Context{"node": "n1"}) },
			wantFunction: testFunction, wantTemplate: "served {node}", wantMessage: "served n1",
		},
		{
			name:         "a placeholder takes a base field",
			log:          func(l *Logger) { l.With(Context{"thread": "t1"}).Warn("learn.test", "thread {thread} is slow", nil) },
			wantFunction: testFunction, wantTemplate: "thread {thread} is slow", wantMessage: "thread t1 is slow",
		},
		{
			name:         "a doubled brace renders as one literal brace",
			log:          func(l *Logger) { l.Debug("learn.test", "a {{literal}} brace", nil) },
			wantFunction: testFunction, wantTemplate: "a {{literal}} brace", wantMessage: "a {literal} brace",
		},
		{
			name:         "a forwarded message is keyed by the function that made it",
			log:          func(l *Logger) { l.Log("error", "learn.test", forwardedNote(), Context{"subject": "x"}) },
			wantFunction: "zettel/logging/recordlog.forwardedNote", wantTemplate: "a forwarded note about {subject}", wantMessage: "a forwarded note about x",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var sink bytes.Buffer
			log := New("learn", &sink, &bytes.Buffer{}, sharedlogging.FixedWindow(sharedlogging.LevelDebug), fixedClock)

			// Act
			tt.log(log)

			// Assert
			rec := decode(t, strings.TrimSpace(sink.String()))
			if want := logsite.Key("learn", tt.wantFunction, tt.wantTemplate); rec["site"] != want {
				t.Errorf("site = %v, want %q (the key of %s, %q)", rec["site"], want, tt.wantFunction, tt.wantTemplate)
			}
			if rec["template"] != tt.wantTemplate {
				t.Errorf("template = %v, want %q", rec["template"], tt.wantTemplate)
			}
			if rec["message"] != tt.wantMessage {
				t.Errorf("message = %v, want %q", rec["message"], tt.wantMessage)
			}
		})
	}
}

func TestTheSiteFollowsTheRecordsRuntime(t *testing.T) {
	// Arrange
	var sink bytes.Buffer
	log := New("tests", &sink, &bytes.Buffer{}, sharedlogging.FixedWindow(sharedlogging.LevelDebug), fixedClock)

	// Act
	log.Info("tests.test", "said", nil)

	// Assert
	want := logsite.Key("tests", "zettel/logging/recordlog.TestTheSiteFollowsTheRecordsRuntime", "said")
	if rec := decode(t, strings.TrimSpace(sink.String())); rec["site"] != want {
		t.Fatalf("site = %v, want %q", rec["site"], want)
	}
}

func TestAnUnrenderableRecordPanics(t *testing.T) {
	tests := []struct {
		name string
		log  func(l *Logger)
	}{
		{name: "a placeholder no field fills", log: func(l *Logger) { l.Error("learn.test", "lost {gone}", Context{"here": 1}) }},
		{name: "a template whose braces do not parse", log: func(l *Logger) { l.Error("learn.test", "unclosed {", nil) }},
		{name: "a forwarded message no Msg made", log: func(l *Logger) { l.Log("info", "learn.test", logsite.Message{}, nil) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var sink bytes.Buffer
			log := New("learn", &sink, &bytes.Buffer{}, sharedlogging.FixedWindow(sharedlogging.LevelDebug), fixedClock)
			defer func() {
				// Assert
				if recover() == nil {
					t.Fatal("the record was written instead of panicking")
				}
				if sink.Len() != 0 {
					t.Errorf("sink got %q, want nothing", sink.String())
				}
			}()

			// Act
			tt.log(log)
		})
	}
}

func TestTheLevelWindowsNotesAreKeyedWhereTheyAreWritten(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "log", "tests.log")
	getenv := func(name string) string {
		if name == "ZETTEL_LOG_LEVEL" {
			return "debug"
		}
		return ""
	}

	// Act
	_, closeFile, err := Open("tests", path, &bytes.Buffer{}, getenv, fixedClock)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := closeFile(); err != nil {
		t.Fatal(err)
	}

	// Assert
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rec := decode(t, strings.TrimSpace(string(body)))
	template := "log level {requested_level} ignored without {until_environment}; starting at info"
	if want := logsite.Key("tests", "zettel/logging.Selection.Note", template); rec["site"] != want || rec["template"] != template {
		t.Fatalf("record = %v, want site %q and template %q", rec, want, template)
	}
}

// repeating is a Logger on a driven clock over SINK.
func repeating(t *testing.T, sink, terminal io.Writer) (*Logger, *clocktest.Fake) {
	clock := clocktest.NewFake(t, fixedClock())
	return newLogger("learn", sink, terminal, sharedlogging.FixedWindow(sharedlogging.LevelDebug), clock.Now, clock), clock
}

func decodeAll(t *testing.T, lines string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(lines) {
		out = append(out, decode(t, line))
	}
	return out
}

func TestRepeatsAreOneCountRecordWhenTheirWindowEnds(t *testing.T) {
	// Arrange
	var sink, terminal bytes.Buffer
	log, clock := repeating(t, &sink, &terminal)
	say := func(took int) {
		log.With(Context{"thread": "t1"}).Measuring("took_ms").Info("learn.serve", "served {thread} in {took_ms} ms", Context{"took_ms": took})
	}

	// Act
	say(50)
	for _, took := range []int{9, 3, 7} {
		clock.Advance(time.Second)
		say(took)
	}
	before := decodeAll(t, sink.String())
	clock.Advance(repeats.Window)

	// Assert
	records := decodeAll(t, sink.String())
	if len(before) != 1 || len(records) != 2 {
		t.Fatalf("records = %d inside the window and %d after it, want 1 and 2", len(before), len(records))
	}
	first, count := records[0], records[1]
	for _, key := range []string{"runtime", "pid", "level", "verbosity", "operation", "site", "template"} {
		if count[key] != first[key] || first[key] == nil {
			t.Errorf("%s = %v, want the repeated record's %v", key, count[key], first[key])
		}
	}
	at := func(d time.Duration) string { return sharedlogging.Timestamp(fixedClock().Add(d)) }
	if count["message"] != "served t1 in 3..9 ms" || count["timestamp"] != at(repeats.Window) {
		t.Errorf("count = %v, want its range and the window's end", count)
	}
	want := map[string]any{
		"thread": "t1", "took_ms": map[string]any{"least": 3.0, "greatest": 9.0},
		"repeats": 3.0, "first_repeat": at(time.Second), "last_repeat": at(3 * time.Second),
	}
	if !reflect.DeepEqual(count["context"], want) {
		t.Errorf("context = %v, want %v", count["context"], want)
	}
}

func TestMeasuringDoesNotLeakIntoItsParent(t *testing.T) {
	// Arrange
	var sink, terminal bytes.Buffer
	log, _ := repeating(t, &sink, &terminal)
	_ = log.Measuring("n").Measuring("m")

	// Act
	log.Info("learn.test", "said", Context{"n": 1})
	log.Info("learn.test", "said", Context{"n": 2})

	// Assert
	if got := len(decodeAll(t, sink.String())); got != 2 {
		t.Errorf("records = %d, want both, since the call declared nothing", got)
	}
}

func TestOnlyInfoRecordsAreFolded(t *testing.T) {
	// Arrange
	var sink, terminal bytes.Buffer
	log, clock := repeating(t, &sink, &terminal)

	// Act
	for range 2 {
		log.Debug("learn.test", "said", nil)
		log.Warn("learn.test", "said", nil)
		log.Error("learn.test", "said", nil)
	}

	// Assert
	if got := len(decodeAll(t, sink.String())); got != 6 || len(clock.Armed()) != 0 {
		t.Errorf("records = %d with %d windows open, want 6 and none", got, len(clock.Armed()))
	}
}

func TestARefusedCountGoesToTheTerminal(t *testing.T) {
	// Arrange
	sink := &closing{}
	var terminal bytes.Buffer
	log, clock := repeating(t, sink, &terminal)
	log.Info("learn.test", "said", nil)
	log.Info("learn.test", "said", nil)

	// Act
	sink.closed = true
	clock.Advance(repeats.Window)

	// Assert
	if !strings.Contains(terminal.String(), "disk full") || !strings.Contains(terminal.String(), `"repeats":1`) {
		t.Errorf("terminal = %q, want the refusal and the count", terminal.String())
	}
}

func TestARecordLikeARefusedOneIsWritten(t *testing.T) {
	// Arrange
	sink := &closing{closed: true}
	var terminal bytes.Buffer
	log, _ := repeating(t, sink, &terminal)
	log.Info("learn.test", "said", nil)

	// Act
	sink.closed = false
	log.Info("learn.test", "said", nil)

	// Assert
	if got := len(decodeAll(t, sink.String())); got != 1 {
		t.Errorf("records = %d, want the one the sink took", got)
	}
}

// closing is a sink that refuses every write once closed.
type closing struct {
	bytes.Buffer
	closed bool
}

func (c *closing) Write(p []byte) (int, error) {
	if c.closed {
		return 0, errors.New("disk full")
	}
	return c.Buffer.Write(p)
}

func TestAFileLetGoOfHoldsItsCounts(t *testing.T) {
	tests := []struct {
		name  string
		letGo func(file *sharedlogging.RotatingFile) error
		in    string
	}{
		{"closed", (*sharedlogging.RotatingFile).Close, ""},
		{"rolled", (*sharedlogging.RotatingFile).Roll, ".1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "learn.log")
			file, err := sharedlogging.OpenRotating(path, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			var terminal bytes.Buffer
			log, clock := repeating(t, file, &terminal)
			log.Info("learn.test", "said", nil)
			log.Info("learn.test", "said", nil)

			// Act
			if err := tt.letGo(file); err != nil {
				t.Fatal(err)
			}

			// Assert
			body, err := os.ReadFile(path + tt.in)
			if err != nil {
				t.Fatal(err)
			}
			records := decodeAll(t, string(body))
			if len(records) != 2 || records[1]["context"].(map[string]any)["repeats"] != 1.0 {
				t.Errorf("records = %v, want the record and its count", records)
			}
			if len(clock.Armed()) != 0 || terminal.Len() != 0 {
				t.Errorf("%d windows open, terminal %q; want nothing left", len(clock.Armed()), terminal.String())
			}
		})
	}
}

func TestACountRefusedAtTheCloseGoesToTheTerminal(t *testing.T) {
	// Arrange
	sink := &heldRefuser{}
	var terminal bytes.Buffer
	log, _ := repeating(t, sink, &terminal)
	log.Info("learn.test", "said", nil)
	log.Info("learn.test", "said", nil)

	// Act
	err := sink.release(refusingWriter{})

	// Assert
	if err != nil {
		t.Errorf("release = %v, want nothing left owing", err)
	}
	if !strings.Contains(terminal.String(), "read-only file system") || !strings.Contains(terminal.String(), `"repeats":1`) {
		t.Errorf("terminal = %q, want the refusal and the count", terminal.String())
	}
}

// heldRefuser is a held sink whose close the test makes.
type heldRefuser struct {
	bytes.Buffer
	release func(io.Writer) error
}

func (h *heldRefuser) BeforeRelease(write func(io.Writer) error) { h.release = write }

func (h *heldRefuser) WriteHeld(record func() []byte) (int, error) { return h.Write(record()) }

func TestARollThatFailsIsRecordedAndTheLogGoesOn(t *testing.T) {
	// Arrange: a log at its cap, and a directory where its replacement goes.
	logPath := filepath.Join(t.TempDir(), "tests.log")
	if err := os.WriteFile(logPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(logPath, sharedlogging.DefaultCapBytes); err != nil {
		t.Fatal(err)
	}
	rolltest.Block(t, logPath)
	var terminal bytes.Buffer
	log, closeFile, err := Open("tests", logPath, &terminal, func(string) string { return "" }, fixedClock)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	log.Info("tests.test", "said", nil)
	closed := closeFile()

	// Assert
	if closed != nil || terminal.Len() != 0 {
		t.Fatalf("close = %v, terminal = %q; want no record refused", closed, terminal.String())
	}
	raw, err := os.ReadFile(sharedlogging.WarningsPath(logPath))
	if err != nil {
		t.Fatal(err)
	}
	rolltest.Require(t, decodeAll(t, string(raw)), rolltest.Record{
		Operation: "tests.log.roll_failed", Level: "error", Log: logPath, Cap: sharedlogging.DefaultCapBytes,
	})
	if info, err := os.Stat(logPath); err != nil || info.Size() <= sharedlogging.DefaultCapBytes {
		t.Errorf("stat = %v, %v; want the record in the file the log was on", info, err)
	}
}

func TestWhatCameOfARollIsRecordedAfterTheWriteThatNeededIt(t *testing.T) {
	tests := []struct {
		name string
		stop func(t *testing.T, path string)
		act  func(log *Logger, clock *clocktest.Fake)
		want rolltest.Record
	}{
		{"a failure, at a count", func(t *testing.T, path string) { rolltest.Block(t, path) },
			func(_ *Logger, clock *clocktest.Fake) { clock.Advance(repeats.Window) },
			rolltest.Record{Operation: "learn.log.roll_failed", Level: "error"}},
		{"a roll left to another process, at a record", func(t *testing.T, path string) { rolltest.Occupy(t, path) },
			func(log *Logger, _ *clocktest.Fake) {
				log.With(Context{"graph": "g"}).Info("learn.other", "said", nil)
			},
			rolltest.Record{Operation: "learn.log.roll_elsewhere", Level: "info"}},
		{"a roll another process made, at a count", func(t *testing.T, path string) { rolltest.RolledByAnother(t, path) },
			func(_ *Logger, clock *clocktest.Fake) { clock.Advance(repeats.Window) },
			rolltest.Record{Operation: "learn.log.roll_elsewhere", Level: "info", Joined: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			file, err := sharedlogging.OpenRotating(filepath.Join(t.TempDir(), "learn.log"), rolltest.Cap, 2)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = file.Close() })
			var terminal bytes.Buffer
			log, clock := repeating(t, file, &terminal)
			log.Info("learn.test", "said", nil)
			log.Info("learn.test", "said", nil)
			rolltest.Fill(t, file, file.Size())
			before, err := file.File().Stat()
			if err != nil {
				t.Fatal(err)
			}
			tt.stop(t, file.Path())

			// Act
			tt.act(log, clock)

			// Assert
			body, err := os.ReadFile(file.Path())
			if err != nil {
				t.Fatal(err)
			}
			tt.want.Log, tt.want.Cap = file.Path(), rolltest.Cap
			rec := rolltest.Require(t, decodeAll(t, string(body)), tt.want)
			if tt.want.Joined {
				rolltest.RequireJoined(t, file, before.Mode().Perm())
			}
			if rec["context"].(map[string]any)["graph"] != nil || terminal.Len() != 0 {
				t.Errorf("record %v, terminal %q; want nothing of the record that needed the roll, and nothing refused", rec, terminal.String())
			}
		})
	}
}

func TestALogThatFailsRightAfterItsRollLeavesBothOnTheTerminal(t *testing.T) {
	// Arrange: a descriptor that fails the roll and then the append.
	file, err := sharedlogging.OpenRotating(filepath.Join(t.TempDir(), "learn.log"), rolltest.Cap, 2)
	if err != nil {
		t.Fatal(err)
	}
	var terminal bytes.Buffer
	log, _ := repeating(t, file, &terminal)
	rolltest.Fill(t, file, 0)
	if err := file.File().Close(); err != nil {
		t.Fatal(err)
	}

	// Act
	log.Info("learn.test", "said", nil)

	// Assert
	for _, operation := range []string{`"operation":"learn.test"`, `"operation":"learn.log.roll_failed"`} {
		if strings.Count(terminal.String(), operation) != 1 {
			t.Errorf("terminal = %q, want %s in it once", terminal.String(), operation)
		}
	}
}

func TestAFailedCloseOfAnOpenedLogIsSaidOnTheTerminal(t *testing.T) {
	// Arrange: a failed roll that nobody has recorded.
	log, closeLog, err := Open("learn", filepath.Join(t.TempDir(), "learn.log"), io.Discard, func(string) string { return "" }, fixedClock)
	if err != nil {
		t.Fatal(err)
	}
	log.out.sink.(*sharedlogging.RotatingPair).Log.KeepOwnStep(sharedlogging.StepDropOldest, errors.New("no room"))
	var terminal bytes.Buffer

	// Act: as every program that opens one closes it.
	sharedlogging.CloseReporting(&terminal, "learn", closeLog)

	// Assert
	if got := terminal.String(); !strings.HasPrefix(got, "learn: closing the log failed: ") || !strings.Contains(got, "no room") {
		t.Errorf("terminal = %q, want the failed roll", got)
	}
}
