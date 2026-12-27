package sessionstate

import "testing"

func TestEveryTabOutcomeReadsBackFromItsWord(t *testing.T) {
	succeeds := map[string]bool{"succeeded": true, "failed": false, "restarted": false, "abandoned": false, "gate_broken": false}
	if got := len(TabOutcomes()); got != len(succeeds) {
		t.Fatalf("%d outcomes, want the %d named here", got, len(succeeds))
	}
	for _, outcome := range TabOutcomes() {
		t.Run(outcome.String(), func(t *testing.T) {
			// Act
			got, err := ParseTabOutcome(outcome.String())

			// Assert
			if err != nil || got != outcome || got.IsZero() {
				t.Fatalf("ParseTabOutcome = (%v, %v), want %v", got, err, outcome)
			}
			if want, known := succeeds[outcome.String()]; !known || got.Succeeded() != want {
				t.Fatalf("Succeeded = %v, want %v (known %v)", got.Succeeded(), want, known)
			}
		})
	}
}

func TestParseTabOutcomeOfAWordThatIsNoOutcome(t *testing.T) {
	tests := []struct {
		name, word string
		want       TabOutcome
		wantErr    bool
	}{
		{name: "the retired word reads as a success", word: "passed", want: TabOutcomeSucceeded},
		{name: "an unknown word is refused", word: "shrugged", wantErr: true},
		{name: "the empty word is refused", word: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := ParseTabOutcome(tt.word)

			// Assert
			if got != tt.want || (err != nil) != tt.wantErr {
				t.Fatalf("ParseTabOutcome(%q) = (%v, %v), want %v, error %v", tt.word, got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestTheZeroTabOutcomeIsARoundStillRunning(t *testing.T) {
	// Act
	var running TabOutcome

	// Assert
	if !running.IsZero() || running.Succeeded() || running.String() != "" {
		t.Fatalf("the zero outcome = %+v, want one that is zero, wordless and no success", running)
	}
}
