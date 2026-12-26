package realtest

import "fmt"

// THE TYPING CHORDS: keys that are evil's and the keyboard's own, bound by
// nothing in lisp/, so relies.json has nothing to hold them to.

var (
	// escapeChord returns evil to normal state, where SPC is the leader.
	escapeChord = Chord{
		Emacs: "<escape>", Keycode: 53,
		Why:        "returns evil to normal state; a no-op when it already is",
		Repeatable: true,
		RepeatWhy:  "in normal state it does nothing, so a second delivery is a no-op",
	}
	// insertChord is `i`, evil's insert-state entry.
	insertChord = Chord{
		Emacs: "i", Keycode: 34,
		Why: "enters insert state, so the characters that follow are typed and not commands",
	}
)

// promptKeycodes is the virtual keycode of every character the prompt is made
// of, on a US layout.
var promptKeycodes = map[rune]int{
	'a': 0, 'e': 14, 'd': 2, 'h': 4, 'i': 34, 'l': 37, 'm': 46, 'n': 45,
	'o': 31, 'p': 35, 'r': 15, 's': 1, 't': 17, ' ': 49,
}

// typingChords spells text as one chord a character. A character with no
// keycode is an error before anything is pressed, so a run never types a
// prompt that is not the one it then looks for.
func typingChords(text string) ([]Chord, error) {
	chords := make([]Chord, 0, len(text))
	for index, char := range text {
		code, known := promptKeycodes[char]
		if !known {
			return nil, fmt.Errorf("character %q at index %d of the prompt has no keycode in promptKeycodes", char, index)
		}
		name := string(char)
		if char == ' ' {
			name = "SPC"
		}
		chords = append(chords, Chord{
			Emacs: name, Keycode: code,
			Why: "types one character of the prompt in the composer's insert state",
		})
	}
	return chords, nil
}
