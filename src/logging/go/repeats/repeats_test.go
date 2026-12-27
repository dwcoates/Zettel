package repeats

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/logging"
	"zettel/logging/clock"
	"zettel/logging/clock/clocktest"
	"zettel/logging/logsite"
)

var began = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

// sink is a Folder on a driven clock, and what its counts were written as.
type sink struct {
	*Folder
	clock  *clocktest.Fake
	counts []Count
	// jumped is how far what the clock reads stands from the clock its
	// windows wait on: a host that slept, or a clock that was set.
	jumped time.Duration
	// now is what the sink's clock reads.
	now func() time.Time
}

// jump moves what the sink's clock reads by d, forward or back, and runs
// nothing: each window still waits as long as before.
func (s *sink) jump(d time.Duration) { s.jumped += d }

// on schedules every window on clock.
func on(c *clocktest.Fake) func() clock.Scheduler {
	return func() clock.Scheduler { return c }
}

func newSink(t *testing.T) *sink {
	s := &sink{clock: clocktest.NewFake(t, began)}
	s.now = func() time.Time { return s.clock.Now().Add(s.jumped) }
	s.Folder = New(Options{Now: s.now, Scheduler: on(s.clock), Write: func(take func() (Count, bool)) {
		if c, ok := take(); ok {
			s.counts = append(s.counts, c)
		}
	}})
	return s
}

func info(template string) Identity {
	return Identity{Runtime: "tests", Level: "info", Verbosity: "normal", Operation: "tests.op", Site: "0123456789ab", Template: template, PID: 1}
}

// admits hands the sink a record now, and answers whether it is written.
func (s *sink) admits(id Identity, fields map[string]any, measuring ...string) bool {
	_, verdict := s.Admit(id, s.now(), fields, measuring)
	return verdict == Full
}

// holdsNothing fails the test unless the table is as New made it.
func (s *sink) holdsNothing(t *testing.T) {
	t.Helper()
	if s.heads != nil || s.oldest != nil || s.newest != nil || s.open != 0 || s.held != 0 {
		t.Errorf("the table holds %d records of %d bytes and a map of %d, want nothing", s.open, s.held, len(s.heads))
	}
	if len(s.clock.Armed()) != 0 || s.stop != nil {
		t.Errorf("%d timers are set for a table that holds nothing", len(s.clock.Armed()))
	}
}

// openTemplates are the templates of the records the table holds, oldest first.
func (s *sink) openTemplates() []string {
	var out []string
	for e := s.oldest; e != nil; e = e.newer {
		out = append(out, e.identity.Template)
	}
	return out
}

type vocabulary struct {
	WindowSeconds     int               `json:"window_seconds"`
	NeverFoldedLevels []string          `json:"never_folded_levels"`
	IdentityFields    []string          `json:"identity_fields"`
	CountFields       map[string]string `json:"count_fields"`
	RangeFields       map[string]string `json:"range_fields"`
	Template          string            `json:"template"`
	Cases             []struct {
		Name      string   `json:"name"`
		Measuring []string `json:"measuring"`
		Records   []struct {
			AtMS    int64          `json:"at_ms"`
			Level   string         `json:"level"`
			Context map[string]any `json:"context"`
		} `json:"records"`
		EndsMS  int64           `json:"ends_ms"`
		Written []writtenRecord `json:"written"`
	} `json:"cases"`
}

type writtenRecord struct {
	AtMS    int64          `json:"at_ms"`
	Message string         `json:"message"`
	Context map[string]any `json:"context"`
	Count   *struct {
		Repeats       int   `json:"repeats"`
		FirstRepeatMS int64 `json:"first_repeat_ms"`
		LastRepeatMS  int64 `json:"last_repeat_ms"`
	} `json:"count"`
}

func readVocabulary(t *testing.T) vocabulary {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "proto", "vocab", "log-repeats.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v vocabulary
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestTheVocabularyNamesWhatThisWriterWrites(t *testing.T) {
	v := readVocabulary(t)

	if got := time.Duration(v.WindowSeconds) * time.Second; got != Window {
		t.Errorf("window = %v, want %v", got, Window)
	}
	if want := map[string]string{"repeats": FieldRepeats, "first_repeat": FieldFirstRepeat, "last_repeat": FieldLastRepeat}; !reflect.DeepEqual(v.CountFields, want) {
		t.Errorf("count_fields = %v, want %v", v.CountFields, want)
	}
	if want := map[string]string{"least": FieldLeast, "greatest": FieldGreatest}; !reflect.DeepEqual(v.RangeFields, want) {
		t.Errorf("range_fields = %v, want %v", v.RangeFields, want)
	}
	var never []string
	for _, level := range []string{"debug", "info", "warn", "error"} {
		s := newSink(t)
		id := info("said")
		id.Level = level
		if s.admits(id, nil); s.admits(id, nil) {
			never = append(never, level)
		}
	}
	if !reflect.DeepEqual(v.NeverFoldedLevels, never) {
		t.Errorf("never_folded_levels = %v, and this writer never folds %v", v.NeverFoldedLevels, never)
	}
	if got, want := len(v.IdentityFields), reflect.TypeFor[Identity]().NumField(); got != want {
		t.Errorf("identity_fields names %d fields, and an Identity holds %d", got, want)
	}
}

func TestTheVocabularysCases(t *testing.T) {
	v := readVocabulary(t)
	for _, tc := range v.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			// Arrange
			clock := clocktest.NewFake(t, began)
			var got []string
			record := func(message string, context map[string]any) {
				encoded, err := json.Marshal(context)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, fmt.Sprintf("%d %s %s", clock.Now().Sub(began).Milliseconds(), message, encoded))
			}
			f := New(Options{Now: clock.Now, Scheduler: on(clock), Write: func(take func() (Count, bool)) {
				if c, ok := take(); ok {
					record(c.Message, c.Context)
				}
			}})

			// Act
			for _, r := range tc.Records {
				clock.Advance(began.Add(time.Duration(r.AtMS) * time.Millisecond).Sub(clock.Now()))
				id := info(v.Template)
				id.Level = r.Level
				if _, verdict := f.Admit(id, clock.Now(), r.Context, tc.Measuring); verdict == Full {
					record(logsite.MustRender(id.Operation, v.Template, r.Context), r.Context)
				}
			}
			clock.Advance(began.Add(time.Duration(tc.EndsMS) * time.Millisecond).Sub(clock.Now()))

			// Assert
			var want []string
			for _, w := range tc.Written {
				if w.Count != nil {
					w.Context[FieldRepeats] = w.Count.Repeats
					w.Context[FieldFirstRepeat] = logging.Timestamp(began.Add(time.Duration(w.Count.FirstRepeatMS) * time.Millisecond))
					w.Context[FieldLastRepeat] = logging.Timestamp(began.Add(time.Duration(w.Count.LastRepeatMS) * time.Millisecond))
				}
				encoded, err := json.Marshal(w.Context)
				if err != nil {
					t.Fatal(err)
				}
				want = append(want, fmt.Sprintf("%d %s %s", w.AtMS, w.Message, encoded))
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("written:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

func TestEveryPartOfTheIdentityMustMatch(t *testing.T) {
	kind := reflect.TypeFor[Identity]()
	for i := range kind.NumField() {
		t.Run(kind.Field(i).Name, func(t *testing.T) {
			// Arrange
			s := newSink(t)
			first := info("said")
			other := first
			if field := reflect.ValueOf(&other).Elem().Field(i); field.Kind() == reflect.Int {
				field.SetInt(2)
			} else {
				field.SetString("another")
			}
			s.admits(first, nil)

			// Act and assert
			if !s.admits(other, nil) {
				t.Error("a record of another identity was counted as a repeat")
			}
			// No record of another level is ever a repeat.
			if s.admits(first, nil) || s.admits(other, nil) != (kind.Field(i).Name == "Level") {
				t.Error("a repeat of either was written")
			}
		})
	}
}

func TestAFieldOnlyOneRecordHoldsKeepsThemApart(t *testing.T) {
	s := newSink(t)
	s.admits(info("said"), map[string]any{"a": 1})

	if !s.admits(info("said"), map[string]any{"a": 1, "took_ms": 1}, "took_ms") {
		t.Error("a record was counted as a repeat of one without its measuring field")
	}
}

func TestACountsTemplateMayNameTheRecordsIdentity(t *testing.T) {
	// Arrange
	s := newSink(t)
	id := info("{workspace_id} in {workspace_dir}: {zettel_session_id} {claude_session_id} {request_id}")
	id.WorkspaceID, id.WorkspaceDir, id.ZettelSessionID, id.ClaudeSessionID, id.RequestID = "w1", "/w", "z1", "c1", ""
	s.admits(id, nil)
	s.admits(id, nil)

	// Act
	s.clock.Advance(Window)

	// Assert
	if got, want := s.counts[0].Message, "w1 in /w: z1 c1 "; got != want {
		t.Errorf("message = %q, want %q", got, want)
	}
}

func TestACountWhoseTemplateNamesNothingPanics(t *testing.T) {
	// Arrange: a writer that did not render its record first.
	s := newSink(t)
	s.admits(info("lost {gone}"), nil)
	s.admits(info("lost {gone}"), nil)
	defer func() {
		// Assert
		if said := fmt.Sprint(recover()); !strings.Contains(said, "tests.op") {
			t.Errorf("panic = %q, want one naming the operation", said)
		}
	}()

	// Act
	s.clock.Advance(Window)
}

func TestAMessageHandedOverIsPartOfTheRecordAndItsCount(t *testing.T) {
	// Arrange
	s := newSink(t)
	id := info("drew {rows} rows")
	id.Message = "drew 3 rows"
	other := id
	other.Message = "drew 4 rows"

	// Act
	s.admits(id, nil)
	s.admits(id, nil)
	written := s.admits(other, nil)
	s.clock.Advance(Window)

	// Assert
	if !written {
		t.Error("another message was counted as a repeat")
	}
	if len(s.counts) != 1 || s.counts[0].Message != "drew 3 rows" {
		t.Errorf("counts = %+v, want one of the first message", s.counts)
	}
}

func TestAWindowEndsWhereItBeganNotAtItsFirstRepeat(t *testing.T) {
	// Arrange
	s := newSink(t)
	s.admits(info("said"), nil)
	s.clock.Advance(50 * time.Second)
	s.admits(info("said"), nil)

	// Act
	s.clock.Advance(10*time.Second - 1)
	early := len(s.counts)
	s.clock.Advance(1)

	// Assert
	if early != 0 || len(s.counts) != 1 {
		t.Errorf("counts = %d before the window's end and %d at it, want 0 and 1", early, len(s.counts))
	}
	s.holdsNothing(t)
}

func TestAQuietSinkHoldsNothing(t *testing.T) {
	// Arrange: a full table, and then never another record.
	s := newSink(t)
	for n := range TableSize {
		s.admits(info("said {n}"), map[string]any{"n": n})
	}
	full, timers := s.open, len(s.clock.Armed())

	// Act
	s.clock.Advance(Window)

	// Assert
	if full != TableSize || timers != 1 {
		t.Errorf("the full table held %d records and %d timers, want %d and 1", full, timers, TableSize)
	}
	s.holdsNothing(t)
	if len(s.counts) != 0 {
		t.Errorf("counts = %+v, want none of records that never repeated", s.counts)
	}
}

func TestEachRecordLeavesAsItsOwnWindowEnds(t *testing.T) {
	// Arrange
	s := newSink(t)
	for _, template := range []string{"first", "second", "third"} {
		s.admits(info(template), nil)
		s.clock.Advance(20 * time.Second)
	}

	for _, left := range [][]string{{"second", "third"}, {"third"}, nil} {
		// Act and assert
		if got := s.openTemplates(); !reflect.DeepEqual(got, left) {
			t.Errorf("open = %v at %v, want %v", got, s.now().Sub(began), left)
		}
		if want := min(len(left), 1); len(s.clock.Armed()) != want {
			t.Errorf("%d timers for %d open records, want %d", len(s.clock.Armed()), len(left), want)
		}
		s.clock.Advance(20 * time.Second)
	}
	s.holdsNothing(t)
}

func TestOneFiringEndsEveryWindowThatIsOver(t *testing.T) {
	// Arrange: a quiet record between two that repeat, all of one instant.
	s := newSink(t)
	for _, template := range []string{"first", "quiet", "last", "first", "last", "last"} {
		s.admits(info(template), nil)
	}

	// Act
	s.clock.Advance(Window)

	// Assert
	var got []string
	for _, c := range s.counts {
		got = append(got, fmt.Sprintf("%s x%d", c.Message, c.Context[FieldRepeats]))
	}
	if want := []string{"first x1", "last x2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("counts = %v, want %v", got, want)
	}
	if s.timers != 1 {
		t.Errorf("%d timers were set, want the one", s.timers)
	}
	s.holdsNothing(t)
}

func TestAClockSetBackHoldsNoRecordPastOneMoreWindow(t *testing.T) {
	// Arrange: the clock goes back by less than a window, so the record's own
	// window seems longer than it is.
	s := newSink(t)
	s.admits(info("early"), nil)
	s.clock.Advance(10 * time.Second)
	s.jump(-50 * time.Second)
	s.admits(info("late"), nil)

	// Act: the timer set at the start would fire now, with neither window over.
	s.clock.Advance(50 * time.Second)
	between := s.openTemplates()
	s.clock.Advance(Window)

	// Assert
	if !reflect.DeepEqual(between, []string{"early", "late"}) {
		t.Errorf("open = %v at the first firing, want both", between)
	}
	s.holdsNothing(t)
}

func TestNoTimerIsSetForLongerThanAWindow(t *testing.T) {
	// Arrange: the clock goes back to before the record as its window ends.
	clock := clocktest.NewFake(t, began)
	jumped := time.Duration(0)
	now := func() time.Time { return clock.Now().Add(jumped) }
	f := New(Options{Now: now, Write: func(func() (Count, bool)) {}, Scheduler: on(clock)})
	f.Admit(info("said"), began, nil, nil)
	clock.Advance(Window - 1)
	jumped = -Window - 20*time.Second

	// Act
	clock.Advance(1)

	// Assert
	waits := clock.Asked()
	if want := []time.Duration{Window, Window}; !reflect.DeepEqual(waits, want) {
		t.Errorf("timers were set for %v, want %v", waits, want)
	}
}

func TestARecordStampedInThePastLeavesAsItsOwnWindowEnds(t *testing.T) {
	tests := []struct {
		name  string
		ago   time.Duration
		waits []time.Duration
	}{
		{name: "it ends before every other", ago: 50 * time.Second, waits: []time.Duration{Window, 10 * time.Second}},
		{name: "it ends with the first", ago: 5 * time.Second, waits: []time.Duration{Window}},
		{name: "it ends after the first", ago: 0, waits: []time.Duration{Window}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a timer is set for an earlier record.
			s := newSink(t)
			s.admits(info("early"), nil)
			s.clock.Advance(5 * time.Second)

			// Act
			for range 2 {
				s.Admit(info("said"), s.now().Add(-tt.ago), nil, nil)
			}
			timers := len(s.clock.Armed())
			set := s.clock.Asked()
			s.clock.Advance(Window - tt.ago)

			// Assert
			if !reflect.DeepEqual(set, tt.waits) || timers != 1 {
				t.Errorf("timers were set for %v and %d wait, want %v and one", set, timers, tt.waits)
			}
			if len(s.counts) != 1 || s.counts[0].Message != "said" {
				t.Errorf("counts = %+v as its window ends, want its own", s.counts)
			}
			s.clock.Advance(Window)
			s.holdsNothing(t)
		})
	}
}

func TestATimerThatFiresAsItIsStoppedDoesNothing(t *testing.T) {
	// Arrange: the firing is under way when a flush empties the table and a
	// new record opens it again.
	s := newSink(t)
	s.admits(info("said"), nil)
	stale := s.timer
	s.Flush(func(Count) {})
	s.clock.Advance(Window / 2)
	s.admits(info("said"), nil)

	// Act
	s.expire(stale)

	// Assert
	if s.open != 1 || len(s.clock.Armed()) != 1 {
		t.Errorf("open = %d with %d timers, want the new record and its one", s.open, len(s.clock.Armed()))
	}
}

func TestARecordPastAWindowWhoseTimerIsLateWritesTheCountFirst(t *testing.T) {
	// Arrange: the host slept, so the clock is past the window and the timer
	// has not fired.
	s := newSink(t)
	s.admits(info("said"), nil)
	s.admits(info("said"), nil)
	s.jump(time.Hour)

	// Act
	written := s.admits(info("said"), nil)

	// Assert
	if !written || len(s.counts) != 1 {
		t.Errorf("written = %v with %d counts, want the record in full after one count", written, len(s.counts))
	}
	if len(s.clock.Armed()) != 1 {
		t.Errorf("%d timers are set, want the new record's alone", len(s.clock.Armed()))
	}
}

func TestAClockSetFarBackStartsANewWindow(t *testing.T) {
	s := newSink(t)
	s.admits(info("said"), nil)
	s.jump(-Window)

	if !s.admits(info("said"), nil) {
		t.Error("a record from before the window was counted in it")
	}
}

func TestAClosedFolderSaysSoAndStillGivesUpItsCounts(t *testing.T) {
	// Arrange
	s := newSink(t)
	s.admits(info("said"), nil)
	s.admits(info("said"), nil)

	// Act
	s.Close()
	_, repeat := s.Admit(info("said"), began, nil, nil)
	_, other := s.Admit(info("another"), began, nil, nil)
	flushed := 0
	s.Flush(func(c Count) { flushed += c.Context[FieldRepeats].(int) })

	// Assert
	if repeat != Closed || other != Closed {
		t.Errorf("verdicts = %v and %v, want both told the folder is closed", repeat, other)
	}
	if flushed != 1 {
		t.Errorf("repeats flushed = %d, want the 1 counted before the close", flushed)
	}
	s.holdsNothing(t)
}

func TestRepeatsStampedOutOfOrderKeepTheirEnds(t *testing.T) {
	// Arrange
	s := newSink(t)
	s.admits(info("said"), nil)

	// Act
	for _, ms := range []time.Duration{20, -5, 10} {
		if _, verdict := s.Admit(info("said"), began.Add(ms*time.Millisecond), nil, nil); verdict != Counted {
			t.Fatal("a repeat was written")
		}
	}
	s.clock.Advance(Window)

	// Assert
	c := s.counts[0].Context
	if c[FieldFirstRepeat] != logging.Timestamp(began.Add(-5*time.Millisecond)) || c[FieldLastRepeat] != logging.Timestamp(began.Add(20*time.Millisecond)) {
		t.Errorf("first_repeat = %v, last_repeat = %v, want the earliest and the latest", c[FieldFirstRepeat], c[FieldLastRepeat])
	}
}

func TestAFullTableWritesOutItsOldest(t *testing.T) {
	// Arrange
	s := newSink(t)
	s.admits(info("said {n}"), map[string]any{"n": 0})
	s.admits(info("said {n}"), map[string]any{"n": 0})
	for n := 1; n < TableSize; n++ {
		s.admits(info("said {n}"), map[string]any{"n": n})
	}
	full := len(s.counts)

	// Act
	s.admits(info("said {n}"), map[string]any{"n": TableSize})

	// Assert
	if full != 0 || len(s.counts) != 1 || s.counts[0].Message != "said 0" {
		t.Fatalf("counts = %d at a full table, then %+v; want none, then the oldest's", full, s.counts)
	}
	if s.open != TableSize {
		t.Errorf("open = %d, want %d", s.open, TableSize)
	}
	if !s.admits(info("said {n}"), map[string]any{"n": 0}) {
		t.Error("the dropped record's next was not written in full")
	}
	if s.admits(info("said {n}"), map[string]any{"n": 2}) {
		t.Error("a record still open was dropped")
	}
}

func TestALargeRecordMakesRoomByWhatItSays(t *testing.T) {
	// Arrange
	s := newSink(t)
	s.admits(info("said"), nil)
	s.admits(info("said"), nil)

	// Act
	large := map[string]any{"v": strings.Repeat("x", TableBytes)}
	written := s.admits(info("said"), large)

	// Assert
	if !written || len(s.counts) != 1 || s.open != 1 {
		t.Fatalf("written = %v, counts = %d, open = %d; want it alone in the table", written, len(s.counts), s.open)
	}
	if s.admits(info("said"), large) {
		t.Error("the large record's repeat was written")
	}
	if !s.admits(info("said"), nil) || s.held > TableBytes {
		t.Errorf("held = %d bytes after a small record, want no more than %d", s.held, TableBytes)
	}
}

func TestADroppedRecordsBufferPassesOnOnlyWhenItIsSmall(t *testing.T) {
	s := newSink(t)
	for _, tt := range []struct {
		size   int
		reused bool
	}{{keptKeyBytes, true}, {keptKeyBytes + 1, false}} {
		// Arrange
		spare := &slot{key: make([]byte, tt.size)}

		// Act
		s.insertLocked(spare, info("said"), began, 7, []byte("key"))

		// Assert
		if reused := cap(spare.key) == tt.size; reused != tt.reused {
			t.Errorf("a buffer of %d bytes passed on = %v, want %v", tt.size, reused, tt.reused)
		}
	}
}

func TestRecordsOfOneHashStayApart(t *testing.T) {
	// Arrange: three keys, all of one hash.
	s := newSink(t)
	insert := func(key string) *slot { return s.insertLocked(nil, info(key), began, 7, []byte(key)).slot }
	a, b, c := insert("a"), insert("b"), insert("c")

	// Act and assert
	for _, step := range []struct {
		drop *slot
		left map[string]*slot
	}{
		{b, map[string]*slot{"a": a, "b": nil, "c": c}},
		{c, map[string]*slot{"a": a, "b": nil, "c": nil}},
		{a, map[string]*slot{"a": nil, "b": nil, "c": nil}},
	} {
		s.dropLocked(step.drop)
		for key, want := range step.left {
			if got := s.findLocked(7, []byte(key)); got != want {
				t.Errorf("%q is in slot %p, want %p", key, got, want)
			}
		}
	}
	s.holdsNothing(t)
}

func TestARefusedRecordIsNeverRepeated(t *testing.T) {
	// Arrange
	s := newSink(t)
	ticket, _ := s.Admit(info("said"), began, nil, nil)

	// Act
	s.Refused(ticket)

	// Assert
	if !s.admits(info("said"), nil) {
		t.Error("a record was counted against one its sink refused")
	}
	s.Refused(ticket)
	if s.admits(info("said"), nil) {
		t.Error("an old ticket forgot a later record")
	}
	s.Refused(Ticket{})
}

func TestRepeatsOfARefusedRecordAreStillCounted(t *testing.T) {
	s := newSink(t)
	ticket, _ := s.Admit(info("said"), began, nil, nil)
	s.admits(info("said"), nil)

	s.Refused(ticket)

	if len(s.counts) != 1 || s.counts[0].Context[FieldRepeats] != 1 {
		t.Errorf("counts = %+v, want one of one repeat", s.counts)
	}
}

func TestFlushWritesEveryOpenCountOldestFirst(t *testing.T) {
	// Arrange
	s := newSink(t)
	for _, n := range []int{1, 2, 3, 1, 3, 3} {
		s.admits(info("said {n}"), map[string]any{"n": n})
	}
	var flushed []string

	// Act
	s.Flush(func(c Count) {
		flushed = append(flushed, fmt.Sprintf("%s x%d", c.Message, c.Context[FieldRepeats]))
	})

	// Assert
	if !reflect.DeepEqual(flushed, []string{"said 1 x1", "said 3 x2"}) {
		t.Errorf("flushed = %v, want each open count, oldest first", flushed)
	}
	s.holdsNothing(t)
	if !s.admits(info("said {n}"), map[string]any{"n": 2}) {
		t.Error("a record written before the flush still folds the next")
	}
	s.clock.Advance(Window)
	if len(s.counts) != 0 {
		t.Errorf("a flushed count was written again: %+v", s.counts)
	}
}

func TestFlushIntoTriesEveryCountAndHandsOverTheRefused(t *testing.T) {
	full := errors.New("no space left on device")
	tests := []struct {
		name             string
		refuses          map[string]bool
		written, handed  []string
		wantErrToContain string
	}{
		{"a sink that takes them all", nil, []string{"said 1", "said 2", "said 3"}, nil, ""},
		{"a sink that refuses two", map[string]bool{"said 1": true, "said 3": true}, []string{"said 2"}, []string{"said 1", "said 3"}, "2 counts of repeated records were refused, the first: no space left"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := newSink(t)
			for _, n := range []int{1, 2, 3, 1, 2, 3} {
				s.admits(info("said {n}"), map[string]any{"n": n})
			}
			var written, handed []string

			// Act
			err := s.FlushInto(func(line []byte) error {
				if tt.refuses[string(line)] {
					return full
				}
				written = append(written, string(line))
				return nil
			}, func(c Count) []byte { return []byte(c.Message) }, func(line []byte) { handed = append(handed, string(line)) })

			// Assert
			if !reflect.DeepEqual(written, tt.written) || !reflect.DeepEqual(handed, tt.handed) {
				t.Errorf("written = %v and handed over = %v, want %v and %v", written, handed, tt.written, tt.handed)
			}
			if tt.wantErrToContain == "" && err != nil || tt.wantErrToContain != "" && (!errors.Is(err, full) || !strings.Contains(err.Error(), tt.wantErrToContain)) {
				t.Errorf("err = %v, want %q", err, tt.wantErrToContain)
			}
			s.holdsNothing(t)
		})
	}
}

func TestGiveUpAnswersEveryOpenCountAndClosesTheFolder(t *testing.T) {
	// Arrange
	s := newSink(t)
	for _, template := range []string{"one", "two", "once", "one", "two"} {
		s.admits(info(template), nil)
	}

	// Act
	lines := s.GiveUp(func(c Count) []byte { return []byte(c.Message) })

	// Assert
	if want := [][]byte{[]byte("one"), []byte("two")}; !reflect.DeepEqual(lines, want) {
		t.Errorf("lines = %q, want %q", lines, want)
	}
	if _, verdict := s.Admit(info("one"), began, nil, nil); verdict != Closed {
		t.Errorf("verdict = %v for a record given up on, want Closed", verdict)
	}
	s.holdsNothing(t)
}

func TestWriteEachTriesEveryLine(t *testing.T) {
	tests := []struct {
		name    string
		refuses string
		refused string
		wantErr string
	}{
		{name: "all are taken"},
		{name: "some are refused", refuses: "ac", refused: "ac", wantErr: "refused a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var tried string
			write := func(line []byte) error {
				tried += string(line)
				if strings.Contains(tt.refuses, string(line)) {
					return fmt.Errorf("refused %s", line)
				}
				return nil
			}

			// Act
			refused, err := WriteEach(write, []byte("a"), []byte("b"), []byte("c"))

			// Assert
			if tried != "abc" || string(refused) != tt.refused {
				t.Errorf("tried %q and refused %q, want every line and %q", tried, refused, tt.refused)
			}
			if got := fmt.Sprint(err); (err == nil) != (tt.wantErr == "") || (err != nil && got != tt.wantErr) {
				t.Errorf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestAWriterThatLeavesItsCountPanics(t *testing.T) {
	// Arrange
	clock := clocktest.NewFake(t, began)
	f := New(Options{Now: clock.Now, Scheduler: on(clock), Write: func(func() (Count, bool)) {}})
	f.Admit(info("said"), began, nil, nil)
	f.Admit(info("said"), began, nil, nil)
	defer func() {
		// Assert
		if recover() == nil {
			t.Error("a count left with its writer was lost in silence")
		}
	}()

	// Act
	f.Admit(info("said"), began.Add(time.Hour), nil, nil)
}

func TestNewRefusesAMissingCollaborator(t *testing.T) {
	whole := Options{Write: func(func() (Count, bool)) {}, Now: time.Now, Scheduler: func() clock.Scheduler { return clock.System{} }}
	for _, tt := range []struct {
		name string
		drop func(*Options)
	}{
		{"writer", func(o *Options) { o.Write = nil }},
		{"clock", func(o *Options) { o.Now = nil }},
		{"timer", func(o *Options) { o.Scheduler = nil }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			o := whole
			tt.drop(&o)
			defer func() {
				// Assert
				if recover() == nil {
					t.Error("New did not panic")
				}
			}()

			// Act
			New(o)
		})
	}
}

func TestSystemAfterFuncStops(t *testing.T) {
	stop := clock.System{}.AfterFunc(time.Hour, func() { t.Error("a stopped function ran") }).Stop
	if !stop() {
		t.Error("stop = false for a function that had not run")
	}
}

func TestEveryRecordIsWrittenOrCountedOnceUnderConcurrentWriters(t *testing.T) {
	// Arrange: more records than the table holds, from several goroutines,
	// with flushes, refusals and the timer racing them, so windows end by
	// every path. One writer lets go of the sink before the others are done;
	// what comes after belongs to the sink in its place. A refused record is
	// its writer's to say, and counts here as written.
	const writers, each = 4, 2000
	var mu sync.Mutex
	total := 0
	add := func(n int) { mu.Lock(); total += n; mu.Unlock() }
	clock := clocktest.NewFake(t, began)
	f := New(Options{Now: clock.Now, Scheduler: on(clock), Write: func(take func() (Count, bool)) {
		if c, ok := take(); ok {
			add(c.Context[FieldRepeats].(int))
		}
	}})
	flush := func() { f.Flush(func(c Count) { add(c.Context[FieldRepeats].(int)) }) }

	// Act
	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				n := i % 3
				if i%2 == 0 {
					n = w*each + i
				}
				ticket, verdict := f.Admit(info("said {n}"), began, map[string]any{"n": n}, nil)
				if verdict != Counted {
					add(1)
				}
				if verdict == Full && i%5 == 0 {
					f.Refused(ticket)
				}
				switch {
				case w == 0 && i == each*3/4:
					f.Close()
					flush()
				case i%500 == 0:
					flush()
				case i%500 == 250:
					clock.Advance(Window)
				}
			}
		}()
	}
	wg.Wait()

	// Assert: with no flush since the close, so nothing was opened behind it.
	if f.open != 0 || len(clock.Armed()) != 0 {
		t.Errorf("%d records are open and %d timers set after the close, want none", f.open, len(clock.Armed()))
	}
	if total != writers*each {
		t.Errorf("records written and counted = %d, want %d", total, writers*each)
	}
}

func TestARecordThatDoesNotFoldAllocatesNothing(t *testing.T) {
	// Arrange: a table already full, as a busy sink's is.
	s := newSink(t)
	id := info("said {n}")
	fields := map[string]any{"n": "", "s": "text", "i": 1, "b": true, "l": []string{"a"}, "d": time.Second, "p": point{1, "a"}}
	values := make([]any, 2*TableSize+200)
	for i := range values {
		values[i] = fmt.Sprintf("record %04d", i)
	}
	next := 0
	admit := func() {
		fields["n"] = values[next]
		next++
		if !s.admits(id, fields) {
			t.Fatal("a distinct record was folded")
		}
	}
	for range 2 * TableSize {
		admit()
	}

	// Act
	allocated := testing.AllocsPerRun(100, admit)

	// Assert
	if allocated != 0 {
		t.Errorf("a record that does not fold allocates %v times, want none", allocated)
	}
}

// BenchmarkQuietSinks says what a process with 400 files holds for them once
// they have gone quiet: each one's table was filled with records the size of
// an ordinary one, and a window has passed since.
func BenchmarkQuietSinks(b *testing.B) {
	const sinks = 400
	live := func() uint64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.GC() // The first moves the pooled buffers to where the second frees them.
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	fields := map[string]any{"path": strings.Repeat("p", 300)}
	values := make([]any, TableSize)
	for i := range values {
		values[i] = i
	}
	var full, quiet uint64
	for range b.N {
		clock := clocktest.NewFake(b, began)
		before := live()
		folders := make([]*Folder, sinks)
		for i := range folders {
			folders[i] = New(Options{Now: clock.Now, Scheduler: on(clock), Write: func(take func() (Count, bool)) { take() }})
			for _, v := range values {
				fields["n"] = v
				folders[i].Admit(info("said {n} of {path}"), began, fields, nil)
			}
		}
		full = live() - before
		clock.Advance(Window)
		quiet = live() - before
		runtime.KeepAlive(folders)
	}
	b.ReportMetric(float64(full)/sinks, "full-B/sink")
	b.ReportMetric(float64(quiet)/sinks, "quiet-B/sink")
}
