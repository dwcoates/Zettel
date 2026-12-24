package repeats

import (
	"testing"
	"time"
)

func TestStandsFor(t *testing.T) {
	last := began.Add(50 * time.Second)
	tests := []struct {
		name, context string
		records       int64
		at            time.Time
		ok            bool
	}{
		{"an ordinary record", `{"x":1}`, 1, began, true},
		{"no context", ``, 1, began, true},
		{"a count", `{"repeats":4,"first_repeat":"2026-12-24T10:00:10Z","last_repeat":"2026-12-24T10:00:50Z"}`, 4, last, true},
		{"a call's own field of a count's name", `{"repeats":4}`, 1, began, true},
		{"a value that holds a count's name", `{"x":{"repeats":4}}`, 1, began, true},
		{"a count of no records", `{"repeats":0,"first_repeat":"2026-12-24T10:00:10Z","last_repeat":"2026-12-24T10:00:50Z"}`, 0, last, false},
		{"a count that is no number", `{"repeats":"four","first_repeat":"2026-12-24T10:00:10Z","last_repeat":"2026-12-24T10:00:50Z"}`, 0, time.Time{}, false},
		{"a last repeat that is no instant", `{"repeats":4,"first_repeat":"2026-12-24T10:00:10Z","last_repeat":"yesterday"}`, 0, time.Time{}, false},
		{"a last repeat that is null", `{"repeats":4,"first_repeat":"2026-12-24T10:00:10Z","last_repeat":null}`, 4, time.Time{}, false},
		{"a context that is no object", `["repeats"]`, 0, time.Time{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			records, at, ok := StandsFor(began, []byte(tt.context))

			if ok != tt.ok || ok && (records != tt.records || !at.Equal(tt.at)) {
				t.Errorf("StandsFor = %d at %v, %v; want %d at %v, %v", records, at, ok, tt.records, tt.at, tt.ok)
			}
		})
	}
}
