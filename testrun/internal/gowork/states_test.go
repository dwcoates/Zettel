package gowork

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// stating is a module that requires and replaces x/lib, and requires a third
// party's module whose checksums it holds.
func stating() map[string]string {
	return map[string]string{
		"app/go.mod": "module x/app // the program\n\ngo 1.24.0\n\nrequire (\n\tx/lib v0.0.0\n\tx/pinned v0.1.0\n\texample.com/a v1.2.0\n)\n\n" +
			"replace x/lib => ../lib\n\nreplace x/pinned v0.1.0 => ../pinned\n",
		"app/go.sum": "example.com/a v1.2.0 h1:src=\nexample.com/a v1.2.0/go.mod h1:mod=\n",
	}
}

func TestCheckHoldsWhatAModuleIsBuiltFromToWhatItStates(t *testing.T) {
	third := Built{Path: "example.com/a", Version: "v1.2.0", Dir: "/cache/a", Sum: "h1:src=", GoModSum: "h1:mod="}
	tests := []struct {
		name string
		// old and new edit the file named.
		file, old, new string
		built          func(root string) Built
		want           string
		// stated is a refusal that is not of what the module leaves unstated.
		stated bool
	}{
		{name: "itself", built: func(r string) Built { return Built{Path: "x/app", Dir: filepath.Join(r, "app")} }},
		{name: "a workspace module it requires and replaces", built: func(r string) Built { return Built{Path: "x/lib", Dir: filepath.Join(r, "lib")} }},
		{name: "a replacement of the one version required", built: func(r string) Built { return Built{Path: "x/pinned", Dir: filepath.Join(r, "pinned")} }},
		{name: "a required module whose checksums it holds", built: func(string) Built { return third }},
		{name: "a workspace module it does not require", file: "app/go.mod", old: "\tx/lib v0.0.0\n",
			built: func(r string) Built { return Built{Path: "x/lib", Dir: filepath.Join(r, "lib")} }, want: "does not require x/lib"},
		{name: "a third party's module it does not require", file: "app/go.mod", old: "\texample.com/a v1.2.0\n",
			built: func(string) Built { return third }, want: "does not require example.com/a"},
		{name: "a workspace module it does not replace", file: "app/go.mod", old: "replace x/lib => ../lib\n",
			built: func(r string) Built { return Built{Path: "x/lib", Dir: filepath.Join(r, "lib")} }, want: "does not replace x/lib by "},
		{name: "a replacement of another version than the one required", file: "app/go.mod", old: "x/pinned v0.1.0 =>", new: "x/pinned v0.2.0 =>",
			built: func(r string) Built { return Built{Path: "x/pinned", Dir: filepath.Join(r, "pinned")} }, want: "does not replace x/pinned by "},
		{name: "a replacement by another directory", file: "app/go.mod", old: "../lib", new: "../fork",
			built: func(r string) Built { return Built{Path: "x/lib", Dir: filepath.Join(r, "lib")} }, want: "and the workspace builds it from "},
		{name: "another version than the one it requires", file: "app/go.mod", old: "example.com/a v1.2.0", new: "example.com/a v1.1.0",
			built: func(string) Built { return third }, want: "requires example.com/a v1.1.0, and the workspace builds v1.2.0"},
		{name: "a source checksum its go.sum lacks", file: "app/go.sum", old: "example.com/a v1.2.0 h1:src=\n",
			built: func(string) Built { return third }, want: "its go.sum lacks example.com/a v1.2.0 h1:src="},
		{name: "a go.mod checksum its go.sum lacks", file: "app/go.sum", old: "example.com/a v1.2.0/go.mod h1:mod=\n",
			built: func(string) Built { return third }, want: "its go.sum lacks example.com/a v1.2.0/go.mod h1:mod="},
		{name: "another checksum than the source's", file: "app/go.sum", old: "h1:src=", new: "h1:other=",
			built: func(string) Built { return third }, want: "its go.sum lacks example.com/a v1.2.0 h1:src="},
		{name: "a source of no checksum", built: func(string) Built {
			b := third
			b.Sum = ""
			return b
		}, want: "no one checksum of example.com/a v1.2.0", stated: true},
		{name: "a go.mod of no checksum", built: func(string) Built {
			b := third
			b.GoModSum = ""
			return b
		}, want: "no one checksum of example.com/a v1.2.0/go.mod", stated: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			files := stating()
			if tt.file != "" {
				edited := strings.Replace(files[tt.file], tt.old, tt.new, 1)
				if edited == files[tt.file] {
					t.Fatalf("%s holds no %q to edit", tt.file, tt.old)
				}
				files[tt.file] = edited
			}
			root := repo(t, files)
			s, err := ReadStated(filepath.Join(root, "app"))
			if err != nil {
				t.Fatal(err)
			}

			// Act
			err = s.Check(tt.built(root))

			// Assert
			if tt.want == "" {
				if err != nil {
					t.Fatalf("Check = %v, want nil", err)
				}
				return
			}
			var unstated *UnstatedError
			if err == nil || !strings.Contains(err.Error(), tt.want) || errors.As(err, &unstated) == tt.stated {
				t.Fatalf("Check = %v, want %q, an UnstatedError: %v", err, tt.want, !tt.stated)
			}
		})
	}
}

func TestReadStatedOfAModuleWithoutAGoSumStatesNoChecksum(t *testing.T) {
	// Arrange
	files := stating()
	delete(files, "app/go.sum")

	// Act
	s, err := ReadStated(filepath.Join(repo(t, files), "app"))

	// Assert
	if err != nil || s.Path != "x/app" || len(s.sums) != 0 {
		t.Fatalf("ReadStated = %+v, %v; want x/app with no checksum", s, err)
	}
}

func TestReadStatedOfAModuleItCannotReadIsAnError(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{name: "no go.mod", files: map[string]string{"app/a.go": ""}, want: "go.mod"},
		{name: "a go.mod that names no module", files: map[string]string{"app/go.mod": "go 1.24.0\n"}, want: "names no module"},
		{name: "a go.sum that cannot be read", files: map[string]string{"app/go.mod": "module x/app\n", "app/go.sum/x": ""}, want: "go.sum"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, err := ReadStated(filepath.Join(repo(t, tt.files), "app"))

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ReadStated = %v, want %q", err, tt.want)
			}
		})
	}
}
