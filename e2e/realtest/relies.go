package realtest

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

// WHAT THE REALTESTS RELY ON, DECLARED ONCE.
//
// A realtest runs by hand, so nothing notices when a log record, a function or
// a key it reads is renamed: that is how all nine stopped being able to pass.
// relies.json names every one of them with the file that declares it and the
// declaration itself. The acts get their records, functions and chords from
// here and nowhere else (TestTheActsSpellNothingTheyRelyOnThemselves), and
// daemon/reposcans/agreements fails the gate when a declaration is gone
// (TestEveryThingTheRealtestsRelyOnIsStillDeclared).

//go:embed relies.json
var reliesJSON []byte

// The kinds of thing a realtest relies on.
const (
	reliedRecordKind    = "record"
	reliedFunctionKind  = "function"
	reliedKeyKind       = "key"
	reliedMilestoneKind = "milestone"
	reliedValueKind     = "value"
)

type relied struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	File        string `json:"file"`
	Declaration string `json:"declaration"`
	Chords      []struct {
		Emacs     string   `json:"emacs"`
		Keycode   int      `json:"keycode"`
		Modifiers []string `json:"modifiers"`
		Why       string   `json:"why"`
		Recorded  string   `json:"recorded"`
	} `json:"chords"`
}

var reliedByID = parseRelied(reliesJSON)

// parseRelied reads the list. A list that does not parse, or that names one id
// twice, is a broken build of this package, so it panics.
func parseRelied(body []byte) map[string]relied {
	var entries []relied
	if err := json.Unmarshal(body, &entries); err != nil {
		panic(fmt.Sprintf("realtest: relies.json does not parse: %v", err))
	}
	out := make(map[string]relied, len(entries))
	for _, entry := range entries {
		if _, twice := out[entry.ID]; twice {
			panic(fmt.Sprintf("realtest: relies.json names %q twice", entry.ID))
		}
		out[entry.ID] = entry
	}
	return out
}

// reliedEntry answers the entry id names. An id the list lacks, or of another
// kind, panics: an act cannot rely on something the list does not declare.
func reliedEntry(id, kind string) relied {
	entry, ok := reliedByID[id]
	if !ok {
		panic(fmt.Sprintf("realtest: relies.json declares nothing called %q", id))
	}
	if entry.Kind != kind {
		panic(fmt.Sprintf("realtest: relies.json declares %q as a %s, not a %s", id, entry.Kind, kind))
	}
	return entry
}

// reliedRecord is the log template of the record id names.
func reliedRecord(id string) string { return reliedEntry(id, reliedRecordKind).Name }

// reliedFunction is the elisp symbol id names.
func reliedFunction(id string) string { return reliedEntry(id, reliedFunctionKind).Name }

// reliedMilestone is the startup milestone id names, as the report spells it.
func reliedMilestone(id string) string { return reliedEntry(id, reliedMilestoneKind).Name }

// reliedValue is the literal id names.
func reliedValue(id string) string { return reliedEntry(id, reliedValueKind).Name }

// reliedChords are the chords that press the binding id names, in order.
func reliedChords(id string) []Chord {
	entry := reliedEntry(id, reliedKeyKind)
	chords := make([]Chord, 0, len(entry.Chords))
	for _, c := range entry.Chords {
		chords = append(chords, Chord{
			Emacs: c.Emacs, Keycode: c.Keycode, Modifiers: c.Modifiers, Why: c.Why, Recorded: c.Recorded,
		})
	}
	return chords
}
