package layouttest

import (
	"encoding/json"
	"maps"
	"os"
	"testing"

	"zettel/shared/layout"
)

func TestTheStandardEntriesAreTheRepositorysOwn(t *testing.T) {
	// Arrange
	body, err := os.ReadFile("../../../../.zettel/layout.json")
	if err != nil {
		t.Fatal(err)
	}
	var real Entries
	if err := json.Unmarshal(body, &real); err != nil {
		t.Fatal(err)
	}

	// Act
	got := Standard()

	// Assert
	if !maps.Equal(got.Sources, real.Sources) || !maps.Equal(got.Artifacts, real.Artifacts) {
		t.Fatalf("Standard = %v, the repository's layout is %v", got, real)
	}
}

func TestMovedMovesEveryEntryAndTheResolverReadsIt(t *testing.T) {
	root := t.TempDir()
	WriteEntries(t, root, Moved())
	for name, at := range Standard().Sources {
		got, err := layout.SourcePath(root, layout.Source(name))
		if err != nil || got != root+"/moved/"+at {
			t.Fatalf("%s = %q, %v", name, got, err)
		}
	}
}

func TestWriteWithOverridesASource(t *testing.T) {
	root := t.TempDir()
	WriteWith(t, root, map[string]string{"prompts": "briefs"})
	got, err := layout.SourcePath(root, layout.Prompts)
	if err != nil || got != root+"/briefs" {
		t.Fatalf("prompts = %q, %v", got, err)
	}
}
