package realtest

import (
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"testing"
)

func panicOf(f func()) (value any) {
	defer func() { value = recover() }()
	f()
	return nil
}

func TestReliedEntryRefusesWhatTheListDoesNotDeclare(t *testing.T) {
	tests := []struct {
		name string
		id   string
		kind string
		want bool
	}{
		{name: "a declared entry of its kind", id: "cycle", kind: reliedRecordKind, want: false},
		{name: "an id the list lacks", id: "no-such-entry", kind: reliedRecordKind, want: true},
		{name: "a declared entry of another kind", id: "cycle", kind: reliedKeyKind, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := panicOf(func() { reliedEntry(test.id, test.kind) })

			if (got != nil) != test.want {
				t.Errorf("reliedEntry(%q, %q) panicked with %v, want a panic: %v", test.id, test.kind, got, test.want)
			}
		})
	}
}

func TestParseReliedRefusesABrokenList(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "not a list", body: `{}`},
		{name: "one id twice", body: `[{"id":"a"},{"id":"a"}]`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := panicOf(func() { parseRelied([]byte(test.body)) })

			if got == nil {
				t.Errorf("parseRelied(%s) did not panic", test.body)
			}
		})
	}
}

func TestReliedChordsAreTheBindingsChordsInOrder(t *testing.T) {
	got := reliedChords("switch-right")

	if len(got) != 1 || got[0].Emacs != "s-}" || got[0].Keycode != 30 ||
		!reflect.DeepEqual(got[0].Modifiers, []string{"command", "shift"}) || got[0].Why == "" {
		t.Errorf(`reliedChords("switch-right") = %+v, want the one cmd+shift chord s-} on keycode 30`, got)
	}
}

// Every act and the code they share takes its records, functions and chords
// from relies.json, so the gate's pin over that list covers all they rely on.
func TestTheActsSpellNothingTheyRelyOnThemselves(t *testing.T) {
	files, err := filepath.Glob("realtest_*_test.go")
	if err != nil {
		t.Fatalf("list the act files: %v", err)
	}
	if len(files) != 3 {
		t.Fatalf("found %d act files %v, want the three acts", len(files), files)
	}
	spelled := regexp.MustCompile(`zettel-[a-z]|\belisp\.|\bfeed\.`)

	for _, file := range append(files, "startup_shared_test.go") {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		set := token.NewFileSet()
		handle := set.AddFile(file, set.Base(), len(source))
		var scan scanner.Scanner
		scan.Init(handle, source, nil, 0)
		previous := ""
		for {
			position, kind, text := scan.Scan()
			if kind == token.EOF {
				break
			}
			if kind == token.STRING {
				value, err := strconv.Unquote(text)
				if err != nil {
					t.Fatalf("unquote %s at %s: %v", text, set.Position(position), err)
				}
				if spelled.MatchString(value) {
					t.Errorf("%s spells %s itself; declare it in relies.json and read it from there",
						set.Position(position), text)
				}
			}
			if kind == token.LBRACE && previous == "Chord" {
				t.Errorf("%s writes a chord itself; declare the binding in relies.json", set.Position(position))
			}
			previous = text
		}
	}
}
