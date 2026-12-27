package reuse

import (
	"slices"
	"strings"
	"testing"

	"zettel/testrun/roster"

	"zettel/testrun/internal/confine"
)

func TestUnplacedNamesEveryFileNoRegionHolds(t *testing.T) {
	// Arrange
	f := newFixture(t)
	lockSet, err := SuiteInputs(f.d, lockSuite)
	if err != nil {
		t.Fatal(err)
	}
	never := roster.Suite{Name: "background-harness", Kind: roster.Script, Path: "tools/test/test-background.sh", NeverReused: "x"}
	all := []roster.Suite{lockSuite, never, {Name: "e2e", Kind: roster.E2E, Path: "tests/e2e", NeverReused: "x"}}
	regions, err := BuildRegions(f.d, all, []string{"scripts/"}, []string{"docs/", "/README.md"}, map[string]*confine.InputSet{"lock": lockSet})
	if err != nil {
		t.Fatal(err)
	}
	files := []string{
		"lock/lock.go",                  // the keyed suite's build graph
		"prompts/p.md",                  // the keyed suite's declared input
		"tools/test/test-background.sh", // a never-reused suite's own script
		"tests/e2e/world_test.go",       // a never-reused suite's own tree
		"scripts/x.sh",                  // an always-run region
		"docs/guide.md",                 // read by no suite
		"README.md",                     // read by no suite, at the repository root
		"newsystem/main.go",             // nowhere
		"lock/sub/inner.go",             // under a flat directory, so nowhere
	}

	// Act
	got := regions.Unplaced(files)

	// Assert
	want := []string{"lock/sub/inner.go", "newsystem/main.go"}
	if !slices.Equal(got, want) {
		t.Fatalf("Unplaced = %v, want %v", got, want)
	}
}

func TestAKeyedSuiteWithoutAnInputSetCannotBePlaced(t *testing.T) {
	// Arrange
	f := newFixture(t)

	// Act
	_, err := BuildRegions(f.d, []roster.Suite{lockSuite}, nil, nil, map[string]*confine.InputSet{})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "lock has no input set") {
		t.Fatalf("err = %v, want the missing set named", err)
	}
}

func TestReportPlacement(t *testing.T) {
	tests := []struct {
		name     string
		unplaced []string
		ok       bool
	}{
		{"every file placed", nil, true},
		{"an unplaced file", []string{"x/y.go"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := &logLines{}

			// Act
			ok := ReportPlacement(log, tt.unplaced)

			// Assert
			if ok != tt.ok || len(log.errs) != len(tt.unplaced) {
				t.Fatalf("ok = %v, errors = %v", ok, log.errs)
			}
			for i, f := range tt.unplaced {
				if !strings.HasPrefix(log.errs[i], "placement: "+f+" is read by no suite and listed nowhere") {
					t.Fatalf("error = %q", log.errs[i])
				}
			}
		})
	}
}

func TestTheRostersPlacementListsAreNarrow(t *testing.T) {
	// No entry may take in the whole module or the whole repository: a list
	// that broad would place code no suite tests.
	for _, list := range [][]string{roster.AlwaysRunRegions, roster.ReadByNoSuite} {
		for _, p := range list {
			if p == "/" || p == "./" || p == "" {
				t.Errorf("%q is too broad to be a placement", p)
			}
		}
	}
}

func TestPlaceRosterPath(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		listDir bool
		files   []string
		dirs    []string
		trees   []string
	}{
		{"a subtree", "prompts/", false, nil, nil, []string{"prompts"}},
		{"a file", "bin/x.sh", false, []string{"bin/x.sh"}, nil, nil},
		{"a file with its directory's listing", "bin/x.sh", true, []string{"bin/x.sh"}, []string{"bin"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			set := confine.NewInputSet()

			// Act
			err := placeRosterPath(f.d, set, tt.path, tt.listDir)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(set.Files(), tt.files) || !slices.Equal(set.Dirs(), tt.dirs) || !slices.Equal(set.Trees(), tt.trees) {
				t.Fatalf("files %v dirs %v trees %v, want %v %v %v", set.Files(), set.Dirs(), set.Trees(), tt.files, tt.dirs, tt.trees)
			}
		})
	}
}
