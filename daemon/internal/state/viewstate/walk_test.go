package viewstate

import (
	"slices"
	"testing"

	idspkg "zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

// subsectionAt is a subsection named NAME at PLACE.
func subsectionAt(name string, place int64) workspacestate.Subsection {
	return workspacestate.Subsection{ID: idspkg.SubsectionID(name), Name: name, Place: place}
}

// placed is one root of a Walk test: a name at a registry place.
type placed struct {
	name  string
	place int64
}

// walkEntryNames spells a Walk's entries: a root by its name, a subsection
// as [name].
func walkEntryNames(entries []WalkEntry[placed]) []string {
	var out []string
	for _, e := range entries {
		if e.Subsection != nil {
			out = append(out, "["+e.Subsection.Name+"]")
			continue
		}
		out = append(out, e.Root.name)
	}
	return out
}

func TestWalk(t *testing.T) {
	roots := []placed{{"b", 20}, {"a", 10}, {"c", 30}}
	tests := []struct {
		name  string
		roots []placed
		subs  []workspacestate.Subsection
		want  []string
	}{
		{name: "roots alone go in place order", roots: roots, want: []string{"a", "b", "c"}},
		{name: "a subsection follows every root", roots: roots, subs: []workspacestate.Subsection{subsectionAt("s", 1)},
			want: []string{"a", "b", "c", "[s]"}},
		{name: "subsections follow every root in their place order", roots: roots,
			subs: []workspacestate.Subsection{subsectionAt("y", 2), subsectionAt("x", 1)}, want: []string{"a", "b", "c", "[x]", "[y]"}},
		{name: "subsections alone go in place order", subs: []workspacestate.Subsection{subsectionAt("y", 2), subsectionAt("x", 1)},
			want: []string{"[x]", "[y]"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := Walk(tt.roots, func(r placed) int64 { return r.place }, tt.subs)

			// Assert
			if names := walkEntryNames(got); !slices.Equal(names, tt.want) {
				t.Fatalf("Walk = %v, want %v", names, tt.want)
			}
		})
	}
}
