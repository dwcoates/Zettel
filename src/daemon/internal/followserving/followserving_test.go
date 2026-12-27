package followserving

import (
	"errors"
	"testing"
)

func TestTrailAsksEachDaemonOnce(t *testing.T) {
	elderMoved, hereMoved := errors.New("the elder: not here"), errors.New("here: not here")
	type step struct {
		address   string
		answer    error
		wantFirst bool
		wantMoved error
	}
	cases := []struct {
		name  string
		steps []step
	}{
		{name: "a first daemon is asked", steps: []step{{address: "elder:1", wantFirst: true}}},
		{name: "this daemon is one to ask like any other", steps: []step{{address: "", answer: hereMoved, wantFirst: true}, {address: "", wantMoved: hereMoved}}},
		{name: "a daemon named after a move is asked", steps: []step{{address: "elder:1", answer: elderMoved, wantFirst: true}, {address: "", wantFirst: true}}},
		{
			name: "a daemon named again answers the last move",
			steps: []step{
				{address: "elder:1", answer: elderMoved, wantFirst: true},
				{address: "", answer: hereMoved, wantFirst: true},
				{address: "elder:1", wantMoved: hereMoved},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var trail Trail
			for i, s := range tc.steps {
				// Act
				first, moved := trail.Ask(s.address)

				// Assert
				if first != s.wantFirst || moved != s.wantMoved {
					t.Fatalf("step %d: Ask(%q) = %t, %v, want %t, %v", i, s.address, first, moved, s.wantFirst, s.wantMoved)
				}
				trail.Moved(s.answer)
			}
		})
	}
}
