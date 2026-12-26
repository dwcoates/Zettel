package realtest

import "testing"

func TestTypingChordsSpellsOneChordACharacter(t *testing.T) {
	got, err := typingChords("a d")

	if err != nil {
		t.Fatalf("typingChords: %v", err)
	}
	want := []struct {
		emacs   string
		keycode int
	}{{"a", 0}, {"SPC", 49}, {"d", 2}}
	if len(got) != len(want) {
		t.Fatalf("typingChords() = %d chords, want %d", len(got), len(want))
	}
	for i, chord := range got {
		if chord.Emacs != want[i].emacs || chord.Keycode != want[i].keycode || chord.Why == "" {
			t.Errorf("chord %d = %+v, want %s on keycode %d with a reason", i, chord, want[i].emacs, want[i].keycode)
		}
	}
}

func TestTypingChordsRefusesACharacterWithNoKeycode(t *testing.T) {
	got, err := typingChords("a?")

	if err == nil || got != nil {
		t.Errorf(`typingChords("a?") = %v, %v, want an error and no chord`, got, err)
	}
}
