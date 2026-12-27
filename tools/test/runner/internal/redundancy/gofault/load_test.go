package gofault

import (
	"strings"
	"testing"
)

func TestParseListRefusesWhatIsNoListing(t *testing.T) {
	// Act
	_, err := ParseList(strings.NewReader(`{"ImportPath":"a"} go: no such module`))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "read go list") {
		t.Fatalf("ParseList: %v", err)
	}
}

func TestMutable(t *testing.T) {
	ours := &struct{ Path, Dir string }{Path: "m"}
	theirs := &struct{ Path, Dir string }{Path: "other"}
	cases := []struct {
		name string
		p    Package
		want bool
	}{
		{"a named package of the module", Package{Module: ours, GoFiles: []string{"a.go"}}, true},
		{"one only needed", Package{Module: ours, GoFiles: []string{"a.go"}, DepOnly: true}, false},
		{"another module's", Package{Module: theirs, GoFiles: []string{"a.go"}}, false},
		{"a standard one", Package{Standard: true, GoFiles: []string{"a.go"}}, false},
		{"one with cgo", Package{Module: ours, GoFiles: []string{"a.go"}, CgoFiles: []string{"c.go"}}, false},
		{"one of tests alone", Package{Module: ours}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := mutable(tc.p, "m")

			// Assert
			if got != tc.want {
				t.Fatalf("mutable = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestAPackageWithoutExportDataIsRefusedByName(t *testing.T) {
	// Arrange: the runtime needs packages this listing lacks.
	pkgs := []Package{{ImportPath: "errors"}}

	// Act
	_, err := newExports(pkgs, "m/"+RuntimeName)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "no export data for") {
		t.Fatalf("newExports: %v", err)
	}
}

func TestShipped(t *testing.T) {
	ours := &struct{ Path, Dir string }{Path: "m"}
	pkg := func(path, name string, imports ...string) Package {
		return Package{ImportPath: path, Name: name, Module: ours, Imports: imports}
	}
	cases := []struct {
		name   string
		listed []Package
		want   []string
	}{
		{"what the programs are built from", []Package{pkg("m/cmd", "main", "m/a", "fmt"), pkg("m/a", "a", "m/b"), pkg("m/b", "b"), pkg("m/fakes", "fakes", "m/b")}, []string{"m/cmd", "m/a", "m/b"}},
		{"all of a library", []Package{pkg("m/a", "a"), pkg("m/fakes", "fakes")}, []string{"m/a", "m/fakes"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := Shipped("m", append(tc.listed, Package{ImportPath: "other", Name: "main", Module: &struct{ Path, Dir string }{Path: "other"}}))

			// Assert
			if len(got) != len(tc.want) {
				t.Fatalf("Shipped = %v, want %v", got, tc.want)
			}
			for _, p := range tc.want {
				if !got[p] {
					t.Errorf("%s is not among %v", p, got)
				}
			}
		})
	}
}
