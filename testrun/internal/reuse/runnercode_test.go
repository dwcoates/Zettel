package reuse

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/confine"
)

func runnerListing(pkgs ...GoPackage) runnerCode {
	r := runnerCode{}
	for _, p := range pkgs {
		r[p.ImportPath] = p
	}
	return r
}

func TestInUnitNamesTheCodeAUnitRunsAndNoOther(t *testing.T) {
	const internal = "zettel/testrun/internal/"
	runner := runnerListing(
		GoPackage{ImportPath: "zettel/testrun", Deps: []string{internal + "plan", internal + "confine"}},
		GoPackage{ImportPath: internal + "plan"},
		GoPackage{ImportPath: internal + "unitcmd", Deps: []string{internal + "confine", internal + "gobuild", internal + "govet"}},
		GoPackage{ImportPath: internal + "verdict"},
		GoPackage{ImportPath: internal + "unitproc"},
		GoPackage{ImportPath: internal + "unitout", Deps: []string{internal + "gotest"}},
		GoPackage{ImportPath: internal + "gotest"},
		GoPackage{ImportPath: internal + "confine"},
		GoPackage{ImportPath: internal + "gobuild", Deps: []string{internal + "command", "os"}},
		GoPackage{ImportPath: internal + "govet"},
		GoPackage{ImportPath: internal + "command"},
		GoPackage{ImportPath: "os", Standard: true},
	)
	always := []string{internal + "confine", internal + "gotest", internal + "unitcmd", internal + "unitout", internal + "unitproc", internal + "verdict"}
	tests := []struct {
		name     string
		commands []string
		want     []string
	}{
		{"a unit that runs no subcommand of its own is started, confined, read and judged", nil, always},
		{"a command brings its package and what it imports", []string{"exec-test"}, append([]string{internal + "command", internal + "gobuild", "os"}, always...)},
		{"a command named twice counts once", []string{"exec-test", "build-tests"}, append([]string{internal + "command", internal + "gobuild", "os"}, always...)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			pkgs, err := runner.inUnit(tt.commands)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range pkgs {
				got = append(got, p.ImportPath)
			}
			want := slices.Clone(tt.want)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("inUnit = %v, want %v", got, want)
			}
		})
	}
}

func TestInUnitRefusesWhatItCannotName(t *testing.T) {
	const internal = "zettel/testrun/internal/"
	whole := []GoPackage{{ImportPath: internal + "confine"}, {ImportPath: internal + "unitcmd"}, {ImportPath: internal + "unitproc"}, {ImportPath: internal + "unitout"}, {ImportPath: internal + "verdict"}}
	tests := []struct {
		name     string
		runner   runnerCode
		commands []string
		want     string
	}{
		{"a subcommand that runs in no unit", runnerListing(whole...), []string{"plan"}, `"plan"`},
		{"a command's package the build does not list", runnerListing(whole...), []string{"exec-test"}, internal + "gobuild"},
		{"the judging package gone from the build", runnerListing(whole[:4]...), nil, internal + "verdict"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			set := confine.NewInputSet()

			// Act
			err := tt.runner.add(set, t.TempDir(), tt.commands)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %s named", err, tt.want)
			}
			if got := set.Files(); len(got) != 0 {
				t.Fatalf("placed %v beside the error", got)
			}
		})
	}
}

func TestListRunnerFailsWithItsListing(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.d.GoList = func(string, string, bool, ...string) ([]GoPackage, error) { return nil, errors.New("go list broke") }

	// Act
	_, err := listRunner(f.d)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "go list broke") {
		t.Fatalf("err = %v, want the listing's", err)
	}
}
