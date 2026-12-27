package run

import (
	"reflect"
	"strings"
	"testing"

	"zettel/testrun/internal/unitout"
)

// namedLines reads each "t:<name>" line as test <name> ending.
type namedLines struct{}

func (namedLines) Line(line string) []unitout.Test {
	name, ok := strings.CutPrefix(line, "t:")
	if !ok {
		return nil
	}
	return []unitout.Test{{Name: name}}
}

func (namedLines) Done(bool) ([]unitout.Test, error) { return nil, nil }

func named(names ...string) []unitout.Test {
	out := make([]unitout.Test, 0, len(names))
	for _, n := range names {
		out = append(out, unitout.Test{Name: n})
	}
	return out
}

func TestStreamedTellsEachTestOnce(t *testing.T) {
	cases := []struct {
		name   string
		reader func() unitout.Reader
		pieces []string
		all    []unitout.Test
		live   []string
		told   []string
	}{
		{name: "a line split across pieces is read whole", reader: func() unitout.Reader { return namedLines{} },
			pieces: []string{"t:a", "a\nt:b\nt:", "c"}, all: named("aa", "b", "cut"),
			live: []string{"aa", "b"}, told: []string{"aa", "b", "cut"}},
		{name: "two tests of one name are both told", reader: func() unitout.Reader { return namedLines{} },
			pieces: []string{"t:a\n"}, all: named("a", "a"), live: []string{"a"}, told: []string{"a", "a"}},
		{name: "a unit with no reader tells its tests at its end", all: named("a"), told: []string{"a"}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var told []string
			s := newStreamed(Spec{Stream: tt.reader}, func(_ Spec, x unitout.Test) { told = append(told, x.Name) })

			// Act
			for _, piece := range tt.pieces {
				s.feed([]byte(piece))
			}
			live := append([]string(nil), told...)
			s.rest(tt.all)

			// Assert
			if !reflect.DeepEqual(live, tt.live) || !reflect.DeepEqual(told, tt.told) {
				t.Fatalf("live %v then %v; want %v then %v", live, told, tt.live, tt.told)
			}
		})
	}
}

func TestRunTellsEachTestOfAUnitBeforeTheUnitsEnd(t *testing.T) {
	// Arrange
	e := &fakeExec{scripts: map[string]script{"u": {output: "t:a\n", exit: 1}}}
	r, _, _ := newRunner(t, 1, e)
	var told []string
	r.TestEnded = func(_ Spec, x unitout.Test) { told = append(told, "test "+x.Name) }
	r.Ended = func(res Result, _ []byte) { told = append(told, "unit "+res.Spec.ID) }
	u := spec("u", "s")
	u.Stream = func() unitout.Reader { return namedLines{} }
	u.Tests = func([]byte, bool) ([]unitout.Test, error) { return named("a", "cut"), nil }

	// Act
	_, _, err := r.Run(t.Context(), []Spec{u})

	// Assert
	want := []string{"test a", "test cut", "unit u"}
	if err != nil || !reflect.DeepEqual(told, want) {
		t.Fatalf("told = %v, %v; want %v", told, err, want)
	}
}
