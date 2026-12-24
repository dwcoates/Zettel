package repeats

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/logging"
	"zettel/logging/logsite"
	"zettel/logging/repeats/repeatstest"
)

var began = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

// sink is a Folder on a driven clock, and what its counts were written as.
type sink struct {
	*Folder
	clock  *repeatstest.Clock
	counts []Count
}

func newSink() *sink {
	s := &sink{clock: repeatstest.NewClock(began)}
	s.Folder = New(Options{AfterFunc: s.clock.AfterFunc, Write: func(take func() (Count, bool)) {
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
	_, written := s.Admit(id, s.clock.Now(), fields, measuring)
	return written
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
	for _, level := range v.NeverFoldedLevels {
		if !logging.IsWarningsLevel(level) {
			t.Errorf("never_folded_levels names %q, which this writer folds", level)
		}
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
			clock := repeatstest.NewClock(began)
			var got []string
			record := func(message string, context map[string]any) {
				encoded, err := json.Marshal(context)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, fmt.Sprintf("%d %s %s", clock.Now().Sub(began).Milliseconds(), message, encoded))
			}
			f := New(Options{AfterFunc: clock.AfterFunc, Write: func(take func() (Count, bool)) {
				if c, ok := take(); ok {
					record(c.Message, c.Context)
				}
			}})

			// Act
			for _, r := range tc.Records {
				clock.Advance(began.Add(time.Duration(r.AtMS) * time.Millisecond).Sub(clock.Now()))
				id := info(v.Template)
				id.Level = r.Level
				if _, written := f.Admit(id, clock.Now(), r.Context, tc.Measuring); written {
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
			s := newSink()
			first := info("said")
			other := first
			switch field := reflect.ValueOf(&other).Elem().Field(i); {
			case kind.Field(i).Name == "Level":
				field.SetString("debug")
			case field.Kind() == reflect.Int:
				field.SetInt(2)
			default:
				field.SetString("another")
			}
			s.admits(first, nil)

			// Act and assert
			if !s.admits(other, nil) {
				t.Error("a record of another identity was counted as a repeat")
			}
			if s.admits(first, nil) || s.admits(other, nil) {
				t.Error("a repeat of either was written")
			}
		})
	}
}

func TestAFieldOnlyOneRecordHoldsKeepsThemApart(t *testing.T) {
	s := newSink()
	s.admits(info("said"), map[string]any{"a": 1})

	if !s.admits(info("said"), map[string]any{"a": 1, "took_ms": 1}, "took_ms") {
		t.Error("a record was counted as a repeat of one without its measuring field")
	}
}

func TestACountsTemplateMayNameTheRecordsIdentity(t *testing.T) {
	// Arrange
	s := newSink()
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
	s := newSink()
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
	s := newSink()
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
	s := newSink()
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
	if s.clock.Pending() != 0 {
		t.Error("a timer outlives the window it ends")
	}
}

func TestARecordPastAWindowWhoseTimerIsLateWritesTheCountFirst(t *testing.T) {
	// Arrange: the host slept, so the wall clock is past the window and the
	// timer has not fired.
	s := newSink()
	s.admits(info("said"), nil)
	s.admits(info("said"), nil)

	// Act
	_, written := s.Admit(info("said"), began.Add(time.Hour), nil, nil)

	// Assert
	if !written || len(s.counts) != 1 {
		t.Errorf("written = %v with %d counts, want the record in full after one count", written, len(s.counts))
	}
	if s.clock.Pending() != 0 {
		t.Error("the ended window's timer is still set")
	}
}

func TestAClockSetFarBackStartsANewWindow(t *testing.T) {
	s := newSink()
	s.admits(info("said"), nil)

	if _, written := s.Admit(info("said"), began.Add(-Window), nil, nil); !written {
		t.Error("a record from before the window was counted in it")
	}
}

func TestRepeatsStampedOutOfOrderKeepTheirEnds(t *testing.T) {
	// Arrange
	s := newSink()
	s.admits(info("said"), nil)

	// Act
	for _, ms := range []time.Duration{20, -5, 10} {
		if _, written := s.Admit(info("said"), began.Add(ms*time.Millisecond), nil, nil); written {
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
	s := newSink()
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
	s := newSink()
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

func TestRecordsOfOneHashStayApart(t *testing.T) {
	// Arrange: three keys, all of one hash.
	s := newSink()
	insert := func(key string) Ticket { return s.insertLocked(info(key), began, 7, []byte(key)) }
	a, b, c := insert("a"), insert("b"), insert("c")

	// Act and assert
	for _, step := range []struct {
		drop Ticket
		left map[string]int
	}{
		{b, map[string]int{"a": a.slot, "b": none, "c": c.slot}},
		{c, map[string]int{"a": a.slot, "b": none, "c": none}},
		{a, map[string]int{"a": none, "b": none, "c": none}},
	} {
		s.dropLocked(step.drop.slot)
		for key, want := range step.left {
			if got := s.findLocked(7, []byte(key)); got != want {
				t.Errorf("%q is in slot %d, want %d", key, got, want)
			}
		}
	}
	if s.oldest != none || s.newest != none || len(s.heads) != 0 {
		t.Error("an emptied table still names a slot")
	}
}

func TestARefusedRecordIsNeverRepeated(t *testing.T) {
	// Arrange
	s := newSink()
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
	s := newSink()
	ticket, _ := s.Admit(info("said"), began, nil, nil)
	s.admits(info("said"), nil)

	s.Refused(ticket)

	if len(s.counts) != 1 || s.counts[0].Context[FieldRepeats] != 1 {
		t.Errorf("counts = %+v, want one of one repeat", s.counts)
	}
}

func TestFlushWritesEveryOpenCountOldestFirst(t *testing.T) {
	// Arrange
	s := newSink()
	for _, n := range []int{1, 2, 3, 1, 3, 3} {
		s.admits(info("said {n}"), map[string]any{"n": n})
	}
	var flushed []string

	// Act
	err := s.Flush(func(c Count) error {
		flushed = append(flushed, fmt.Sprintf("%s x%d", c.Message, c.Context[FieldRepeats]))
		return nil
	})

	// Assert
	if err != nil || !reflect.DeepEqual(flushed, []string{"said 1 x1", "said 3 x2"}) {
		t.Errorf("flushed = %v, %v; want each open count, oldest first", flushed, err)
	}
	if !s.admits(info("said {n}"), map[string]any{"n": 2}) {
		t.Error("a record written before the flush still folds the next")
	}
	s.clock.Advance(Window)
	if len(s.counts) != 0 {
		t.Errorf("a flushed count was written again: %+v", s.counts)
	}
}

func TestAFlushThatIsRefusedKeepsTheCounts(t *testing.T) {
	// Arrange
	s := newSink()
	for _, n := range []int{1, 2, 1, 2} {
		s.admits(info("said {n}"), map[string]any{"n": n})
	}
	full := errors.New("no space left on device")
	asked := 0

	// Act
	err := s.Flush(func(Count) error { asked++; return full })
	s.clock.Advance(Window)

	// Assert
	if !errors.Is(err, full) || !strings.Contains(err.Error(), "1 more tests.op records was refused, with 2 records still open") || asked != 1 {
		t.Errorf("err = %v after %d counts, want the refusal after the first", err, asked)
	}
	if len(s.counts) != 2 {
		t.Errorf("counts = %d at the windows' end, want both", len(s.counts))
	}
}

func TestAWriterThatLeavesItsCountPanics(t *testing.T) {
	// Arrange
	f := New(Options{AfterFunc: repeatstest.NewClock(began).AfterFunc, Write: func(func() (Count, bool)) {}})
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
	for _, o := range []Options{{Write: func(func() (Count, bool)) {}}, {AfterFunc: SystemAfterFunc}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("New(%+v) did not panic", o)
				}
			}()
			New(o)
		}()
	}
}

func TestSystemAfterFuncStops(t *testing.T) {
	stop := SystemAfterFunc(time.Hour, func() { t.Error("a stopped function ran") })
	if !stop() {
		t.Error("stop = false for a function that had not run")
	}
}

func TestEveryRecordIsWrittenOrCountedOnceUnderConcurrentWriters(t *testing.T) {
	// Arrange: more records than the table holds, from several goroutines,
	// with a flush racing them, so windows end by every path but time.
	const writers, each = 4, 2000
	var mu sync.Mutex
	total := 0
	add := func(n int) { mu.Lock(); total += n; mu.Unlock() }
	f := New(Options{AfterFunc: repeatstest.NewClock(began).AfterFunc, Write: func(take func() (Count, bool)) {
		if c, ok := take(); ok {
			add(c.Context[FieldRepeats].(int))
		}
	}})
	flush := func() {
		if err := f.Flush(func(c Count) error { add(c.Context[FieldRepeats].(int)); return nil }); err != nil {
			t.Error(err)
		}
	}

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
				if _, written := f.Admit(info("said {n}"), began, map[string]any{"n": n}, nil); written {
					add(1)
				}
				if i%500 == 0 {
					flush()
				}
			}
		}()
	}
	wg.Wait()
	flush()

	// Assert
	if total != writers*each {
		t.Errorf("records written and counted = %d, want %d", total, writers*each)
	}
}

func TestARecordThatDoesNotFoldAllocatesNothing(t *testing.T) {
	// Arrange: a table already full, as a busy sink's is.
	s := newSink()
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
