package repeats

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

type name string

type shout string

func (s shout) String() string { return strings.ToUpper(string(s)) }

// spelledOut is a Stringer, and refusal an error, whose methods read the value
// behind the pointer: each panics on a nil one.
type spelledOut struct{ s string }

func (s *spelledOut) String() string { return s.s }

type refusal struct{ cause error }

func (r *refusal) Error() string { return "refused: " + r.cause.Error() }

type point struct {
	X int
	y string
}

func TestOnlyEqualValuesRepeat(t *testing.T) {
	number := 3
	tests := []struct {
		name        string
		first, next any
		repeats     bool
	}{
		{"strings", "a", "a", true},
		{"other strings", "a", "b", false},
		{"nil", nil, nil, true},
		{"nil and nothing said", nil, "", false},
		{"true", true, true, true},
		{"true and false", true, false, false},
		{"numbers", 7, 7, true},
		{"negative numbers", int64(-7), int64(7), false},
		{"a number and its spelling", 7, "7", false},
		{"durations", time.Second, time.Second, true},
		{"other durations", time.Second, time.Minute, false},
		{"unsigned", uint8(1), uint8(2), false},
		{"floats", 0.5, 0.5, true},
		{"other floats", 0.5, 0.25, false},
		{"named strings", name("a"), name("a"), true},
		{"one spelling of two types", name("a"), shout("a"), false},
		{"string lists", []string{"a", "b"}, []string{"a", "b"}, true},
		{"string lists split elsewhere", []string{"ab", ""}, []string{"a", "b"}, false},
		{"a nil list and an empty one", []string(nil), []string{}, false},
		{"nil lists", []string(nil), []string(nil), true},
		{"number lists", []uint32{1, 2}, []uint32{1, 2}, true},
		{"other number lists", []uint32{1, 2}, []uint32{1, 3}, false},
		{"a nil number list and an empty one", []int(nil), []int{}, false},
		{"mixed lists", []any{1, "a", nil, true}, []any{1, "a", nil, true}, true},
		{"other mixed lists", []any{1, "a", nil, true}, []any{1, "a", nil, false}, false},
		{"structs", point{1, "a"}, point{1, "a"}, true},
		{"structs that differ where JSON does not show it", point{1, "a"}, point{1, "b"}, false},
		{"instants", began, began, true},
		{"other instants", began, began.Add(1), false},
		{"maps", map[string]any{"a": 1, "b": 2}, map[string]any{"b": 2, "a": 1}, true},
		{"other maps", map[string]any{"a": 1}, map[string]any{"a": 2}, false},
		{"errors", errors.New("a"), errors.New("a"), true},
		{"other errors", errors.New("a"), errors.New("b"), false},
		{"values no JSON holds", map[string]any{"f": func() {}}, map[string]any{"g": func() {}}, false},
		{"pointers", &number, &number, true},
		{"nil pointers to a Stringer", (*spelledOut)(nil), (*spelledOut)(nil), true},
		{"a nil pointer to a Stringer and one that is not", (*spelledOut)(nil), &spelledOut{"a"}, false},
		{"nil pointers to an error", (*refusal)(nil), (*refusal)(nil), true},
		{"a nil pointer to an error and one that is not", (*refusal)(nil), &refusal{errors.New("a")}, false},
		{"errors whose own method panics", &refusal{}, &refusal{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := newSink(t)
			s.admits(info("said"), map[string]any{"v": tt.first})

			// Act
			written := s.admits(info("said"), map[string]any{"v": tt.next})

			// Assert
			if written == tt.repeats {
				t.Errorf("written = %v, want %v", written, !tt.repeats)
			}
		})
	}
}

func TestACountKeepsWhatTheRecordSaid(t *testing.T) {
	tests := []struct {
		name        string
		value       any
		wantText    string
		wantContext string
	}{
		{"a string list", []string{"a", "b"}, "[a b]", `["a","b"]`},
		{"a spelled value", shout("hey"), "HEY", `"hey"`},
		{"a duration", 1500 * time.Millisecond, "1.5s", `1500000000`},
		{"a struct", point{4, "b"}, "{4 b}", `{"X":4}`},
		{"a map of numbers", map[string]any{"n": 9007199254740993, "f": 0.5, "l": []int{1}}, "map[f:0.5 l:[1] n:9007199254740993]", `{"f":0.5,"l":[1],"n":9007199254740993}`},
		{"a number past every integer", json.RawMessage(`1e30`), "[49 101 51 48]", `1e+30`},
		{"a number past every float", json.RawMessage(`1e999`), "[49 101 57 57 57]", `"1e999"`},
		{"an error", errors.New("gone"), "gone", `{}`},
		{"no number JSON holds", math.NaN(), "NaN", `"NaN"`},
		{"infinity", float32(math.Inf(-1)), "-Inf", `"-Inf"`},
		{"an unsigned number past every signed one", map[string]any{"n": uint64(math.MaxUint64)}, "map[n:18446744073709551615]", `{"n":18446744073709551615}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := newSink(t)
			s.admits(info("said {v}"), map[string]any{"v": tt.value})
			s.admits(info("said {v}"), map[string]any{"v": tt.value})

			// Act
			s.clock.Advance(Window)

			// Assert
			if len(s.counts) != 1 {
				t.Fatalf("counts = %d, want 1", len(s.counts))
			}
			if got, want := s.counts[0].Message, "said "+tt.wantText; got != want {
				t.Errorf("message = %q, want %q", got, want)
			}
			encoded, err := json.Marshal(s.counts[0].Context["v"])
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != tt.wantContext {
				t.Errorf("context = %s, want %s", encoded, tt.wantContext)
			}
		})
	}
}

func TestACountSpellsAValueNoJSONHolds(t *testing.T) {
	// Arrange
	s := newSink(t)
	c := make(chan int)
	s.admits(info("said"), map[string]any{"v": c})
	s.admits(info("said"), map[string]any{"v": c})

	// Act
	s.clock.Advance(Window)

	// Assert
	if got, want := s.counts[0].Context["v"], fmt.Sprint(c); got != want {
		t.Errorf("context = %v, want %v", got, want)
	}
}

func TestAValueWhoseMethodPanicsIsStillCounted(t *testing.T) {
	for _, tt := range []struct {
		name  string
		value any
		want  string
	}{
		{"a nil pointer to a Stringer", (*spelledOut)(nil), "null"},
		{"a nil pointer to an error", (*refusal)(nil), "null"},
		{"an error that wraps no cause", &refusal{}, "{}"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a call whose template does not name the value.
			s := newSink(t)
			s.admits(info("said"), map[string]any{"v": tt.value})
			s.admits(info("said"), map[string]any{"v": tt.value})

			// Act
			s.clock.Advance(Window)

			// Assert
			encoded, err := json.Marshal(s.counts[0].Context["v"])
			if err != nil || string(encoded) != tt.want {
				t.Errorf("context = %s, %v; want %s", encoded, err, tt.want)
			}
		})
	}
}

// loud is a value whose method logs, as a careless one may.
type loud struct{ log func() }

func (l loud) String() string { l.log(); return "loud" }

func TestAValuesOwnMethodMayLog(t *testing.T) {
	// Arrange: the method writes to the very sink the record is for.
	s := newSink(t)
	value := loud{log: func() { s.admits(info("spelled a value"), nil) }}

	// Act
	s.admits(info("said {v}"), map[string]any{"v": value})
	s.admits(info("said {v}"), map[string]any{"v": value})
	s.clock.Advance(Window)

	// Assert
	if len(s.counts) != 2 {
		t.Errorf("counts = %+v, want one of the record and one of what its value said", s.counts)
	}
}

func TestACountHoldsNothingItsCallerMayChange(t *testing.T) {
	// Arrange
	s := newSink(t)
	list, nested := []string{"a"}, map[string]any{"k": "a"}
	fields := map[string]any{"list": list, "nested": nested}
	s.admits(info("said"), fields)
	s.admits(info("said"), fields)

	// Act
	list[0], nested["k"], fields["more"] = "b", "b", true
	s.clock.Advance(Window)

	// Assert
	c := s.counts[0].Context
	if c["list"].([]string)[0] != "a" || c["nested"].(map[string]any)["k"] != "a" || c["more"] != nil {
		t.Errorf("context = %v, want what the record said", c)
	}
}

func TestRangesHoldEveryKindOfNumber(t *testing.T) {
	tests := []struct {
		name            string
		values          []any
		least, greatest any
		text            string
	}{
		{"one value", []any{5}, int64(5), int64(5), "5"},
		{"signed", []any{int8(3), int8(-3), int8(0)}, int64(-3), int64(3), "-3..3"},
		{"unsigned", []any{uint16(3), uint16(9)}, int64(3), int64(9), "3..9"},
		{"past the signed range", []any{uint64(1 << 63), uint64(1)}, int64(1), float64(1 << 63), "1..9223372036854775808"},
		{"floats", []any{0.5, 0.25}, 0.25, 0.5, "0.25..0.5"},
		{"durations", []any{time.Second, time.Millisecond}, int64(time.Millisecond), int64(time.Second), "1ms..1s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := newSink(t)
			s.admits(info("took {n}"), map[string]any{"n": 1000}, "n")

			// Act
			for _, v := range tt.values {
				s.admits(info("took {n}"), map[string]any{"n": v}, "n")
			}
			s.clock.Advance(Window)

			// Assert
			if got, want := s.counts[0].Message, "took "+tt.text; got != want {
				t.Errorf("message = %q, want %q", got, want)
			}
			if got, want := s.counts[0].Context["n"], map[string]any{FieldLeast: tt.least, FieldGreatest: tt.greatest}; !reflect.DeepEqual(got, want) {
				t.Errorf("range = %#v, want %#v", got, want)
			}
		})
	}
}

func TestAMeasuringFieldTheCallLeftOutMeasuresNothing(t *testing.T) {
	s := newSink(t)
	s.admits(info("said"), nil, "took_ms")
	s.admits(info("said"), nil, "took_ms")

	s.clock.Advance(Window)

	if _, held := s.counts[0].Context["took_ms"]; held {
		t.Error("the count holds a range of a field no record held")
	}
}

func TestAMeasuringFieldThatIsNoNumberPanics(t *testing.T) {
	defer func() {
		if said := fmt.Sprint(recover()); !strings.Contains(said, `"remote"`) || !strings.Contains(said, "no number") {
			t.Errorf("panic = %q, want one naming the field", said)
		}
	}()
	newSink(t).admits(info("said"), map[string]any{"remote": "127.0.0.1:1"}, "remote")
}

func TestRequireNumbers(t *testing.T) {
	tests := []struct {
		name   string
		fields map[string]any
		panics bool
	}{
		{"every kind a call passes", map[string]any{"n": 1, "u": uint32(1), "d": time.Second, "f": 0.5}, false},
		{"a field the record does not hold", nil, false},
		{"a string", map[string]any{"n": "1"}, true},
		{"nil", map[string]any{"n": nil}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if panicked := recover() != nil; panicked != tt.panics {
					t.Errorf("panicked = %v, want %v", panicked, tt.panics)
				}
			}()
			RequireNumbers(tt.fields, []string{"n", "u", "d", "f"})
		})
	}
}
