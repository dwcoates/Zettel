package run

import (
	"bytes"

	"zettel/testrun/internal/unitout"
)

// streamed tells each test of one unit once: as its output says it ended, and,
// for one the output never said before the unit ended, with the unit.
//
// feed runs on the executor's goroutine, and rest once that process's Wait has
// returned, which is after its last call.
type streamed struct {
	spec    Spec
	reader  unitout.Reader
	tell    func(Spec, unitout.Test)
	partial []byte
	told    map[string]int
}

func newStreamed(spec Spec, tell func(Spec, unitout.Test)) *streamed {
	s := &streamed{spec: spec, tell: tell, told: map[string]int{}}
	if spec.Stream != nil {
		s.reader = spec.Stream()
	}
	return s
}

// feed reads the next piece of the unit's output.
func (s *streamed) feed(piece []byte) {
	s.partial = append(s.partial, piece...)
	for {
		line, after, whole := bytes.Cut(s.partial, []byte("\n"))
		if !whole {
			return
		}
		for _, t := range s.reader.Line(string(line)) {
			s.told[t.Name]++
			s.tell(s.spec, t)
		}
		s.partial = after
	}
}

// rest tells every test of TESTS not told while the unit ran.
func (s *streamed) rest(tests []unitout.Test) {
	for _, t := range tests {
		if s.told[t.Name] > 0 {
			s.told[t.Name]--
			continue
		}
		s.tell(s.spec, t)
	}
}
