package gowork

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/command/commandtest"
)

// repo lays out files under a temporary repository root.
func repo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// agreeing is a workspace of two modules, one requiring the other, that
// builds what each module states.
func agreeing() map[string]string {
	return map[string]string{
		"go.work": "// why\ngo 1.24.0\n\nuse (\n\t./app // the program\n\t./lib\n)\n",
		"app/go.mod": "module x/app\n\ngo 1.24.0\n\nrequire (\n\tx/lib v0.0.0\n\texample.com/a v1.2.0\n)\n\n" +
			"require example.com/b v0.1.0 // indirect\n\nreplace x/lib => ../lib\n",
		"lib/go.mod": "module x/lib\n\ngo 1.24.0\n\nrequire example.com/a v1.2.0\n",
	}
}

func selecting(versions map[string]string) Selector {
	return func(string) (map[string]string, error) { return versions, nil }
}

var agreed = map[string]string{"x/app": "", "x/lib": "", "example.com/a": "v1.2.0", "example.com/b": "v0.1.0"}

func TestCheckPassesAWorkspaceThatBuildsWhatItsModulesState(t *testing.T) {
	if err := Check(repo(t, agreeing()), selecting(agreed)); err != nil {
		t.Fatalf("Check = %v, want nil", err)
	}
}

func TestCheckRefusesAWorkspaceThatWouldBuildSomethingElse(t *testing.T) {
	tests := []struct {
		name     string
		file     string
		old, new string
		selected map[string]string
		want     string
	}{
		{name: "a module behind the version the workspace selects", file: "lib/go.mod", old: "v1.2.0", new: "v1.1.0",
			want: `lib/go.mod says "require example.com/a v1.1.0"; the workspace selects v1.2.0`},
		{name: "a selected version no module names", selected: map[string]string{"x/lib": "", "example.com/a": "v1.2.0", "example.com/b": "v0.9.0"},
			want: `app/go.mod says "require example.com/b v0.1.0"; the workspace selects v0.9.0`},
		{name: "a requirement the workspace does not hold", selected: map[string]string{"x/lib": "", "example.com/a": "v1.2.0"},
			want: `app/go.mod says "require example.com/b v0.1.0", which the workspace does not build from`},
		{name: "a module of another Go version", file: "lib/go.mod", old: "go 1.24.0", new: "go 1.23.0",
			want: `lib/go.mod says "go 1.23.0"; go.work says go 1.24.0`},
		{name: "a toolchain in go.work", file: "go.work", old: "go 1.24.0", new: "go 1.24.0\ntoolchain go1.24.9",
			want: `go.work says "toolchain go1.24.9"; it may hold only go and use`},
		{name: "a replacement in go.work", file: "go.work", old: "go 1.24.0", new: "go 1.24.0\nreplace example.com/a => ./a",
			want: `go.work says "replace example.com/a => ./a"`},
		{name: "a debug setting in a module", file: "lib/go.mod", old: "go 1.24.0", new: "go 1.24.0\ngodebug panicnil=1",
			want: `lib/go.mod says "godebug panicnil=1", which reaches every module`},
		{name: "an exclusion in a module", file: "lib/go.mod", old: "go 1.24.0", new: "go 1.24.0\nexclude example.com/a v1.3.0",
			want: `lib/go.mod says "exclude example.com/a v1.3.0", which reaches every module`},
		{name: "a replacement by a directory outside the workspace", file: "app/go.mod", old: "=> ../lib", new: "=> ../fork",
			want: `app/go.mod says "replace x/lib => ../fork"; it may replace a module only by the directory of another module`},
		{name: "a replacement by another module's version", file: "app/go.mod", old: "=> ../lib", new: "=> example.com/lib v1.0.0",
			want: `app/go.mod says "replace x/lib => example.com/lib v1.0.0"; it may replace`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			files := agreeing()
			if tt.file != "" {
				changed := strings.Replace(files[tt.file], tt.old, tt.new, 1)
				if changed == files[tt.file] {
					t.Fatalf("%s holds no %q to change", tt.file, tt.old)
				}
				files[tt.file] = changed
			}
			selected := tt.selected
			if selected == nil {
				selected = agreed
			}

			// Act
			err := Check(repo(t, files), selecting(selected))

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Check = %v, want one saying %q", err, tt.want)
			}
		})
	}
}

func TestCheckNamesEveryProblemAtOnce(t *testing.T) {
	// Arrange
	files := agreeing()
	files["app/go.mod"] = strings.Replace(files["app/go.mod"], "v0.1.0", "v0.0.9", 1)
	files["lib/go.mod"] = strings.Replace(files["lib/go.mod"], "v1.2.0", "v1.1.0", 1)

	// Act
	err := Check(repo(t, files), selecting(agreed))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "app/go.mod") || !strings.Contains(err.Error(), "lib/go.mod") {
		t.Fatalf("Check = %v, want both modules named", err)
	}
}

func TestCheckNamesItsProblemsBesideAFailedListing(t *testing.T) {
	// Arrange: a toolchain line, a module without its go.mod, and so a listing
	// that fails.
	files := agreeing()
	files["go.work"] = strings.Replace(files["go.work"], "go 1.24.0", "go 1.24.0\ntoolchain go1.24.9", 1)

	// Act
	err := Check(repo(t, files), func(string) (map[string]string, error) { return nil, errors.New("no answer") })

	// Assert
	if err == nil || !strings.Contains(err.Error(), "toolchain go1.24.9") || !strings.Contains(err.Error(), "no answer") {
		t.Fatalf("Check = %v, want the toolchain and the failed listing both named", err)
	}
}

func TestAWorkspaceThatCannotBeReadIsAnError(t *testing.T) {
	failed := errors.New("no answer")
	tests := []struct {
		name     string
		drop     string
		work     string
		selector Selector
		want     string
	}{
		{name: "no go.work", drop: "go.work", want: "go.work"},
		{name: "a go.work naming no module", work: "go 1.24.0\n", want: "names no Go version or no module"},
		{name: "a go.work naming no Go version", work: "use ./lib\n", want: "names no Go version or no module"},
		{name: "a module without its go.mod", drop: "lib/go.mod", want: "lib/go.mod"},
		{name: "a selection that fails", selector: func(string) (map[string]string, error) { return nil, failed }, want: "no answer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			files := agreeing()
			delete(files, tt.drop)
			if tt.work != "" {
				files["go.work"] = tt.work
			}
			selector := tt.selector
			if selector == nil {
				selector = selecting(agreed)
			}

			// Act
			err := Check(repo(t, files), selector)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Check = %v, want one saying %q", err, tt.want)
			}
		})
	}
}

func TestFilesAreWhatAGoCommandReadsOfTheWorkspace(t *testing.T) {
	// Arrange: one module has sums and the other has none.
	files := agreeing()
	files["go.work.sum"], files["app/go.sum"] = "", ""

	// Act
	got, err := Files(repo(t, files))

	// Assert
	want := []string{"go.work", "app/go.mod", "lib/go.mod", "go.work.sum", "app/go.sum"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("Files = %v, %v; want %v", got, err, want)
	}
}

func TestFilesOfARepositoryWithoutAWorkspaceIsAnError(t *testing.T) {
	if got, err := Files(t.TempDir()); err == nil {
		t.Fatalf("Files = %v, want an error", got)
	}
}

func TestFilesSurfacesASumItCannotExamine(t *testing.T) {
	// Arrange: a module's directory is a file, so nothing can stand in it.
	files := agreeing()
	delete(files, "lib/go.mod")
	files["lib"] = ""

	// Act
	got, err := Files(repo(t, files))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "lib/go.sum") {
		t.Fatalf("Files = %v, %v; want an error naming lib/go.sum", got, err)
	}
}

func TestExecSelectReadsTheVersionsTheWorkspaceSelects(t *testing.T) {
	// Arrange: the go on PATH answers only for a copy of the workspace that
	// names the modules where they stand and holds its sums.
	files := agreeing()
	files["go.work.sum"] = "example.com/a v1.2.0 h1:x\n"
	root := repo(t, files)
	commandtest.OnPath(t, "go", "#!/bin/sh\n"+
		`[ "$GOWORK" != "`+root+`/go.work" ] || { echo "GOWORK is the checkout's own" >&2; exit 1; }`+"\n"+
		`grep -qxF 'use "`+root+`/lib"' "$GOWORK" && grep -q h1:x "$GOWORK.sum" || { cat "$GOWORK" "$GOWORK.sum" >&2; exit 1; }`+"\n"+
		`printf 'x/lib \nexample.com/a v1.2.0\n'`+"\n")

	// Act
	got, err := ExecSelect(root)

	// Assert
	want := map[string]string{"x/lib": "", "example.com/a": "v1.2.0"}
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("ExecSelect = %v, %v; want %v", got, err, want)
	}
}

func TestExecSelectRefusesSumsTheWorkspaceLacksAndLeavesTheCheckoutAlone(t *testing.T) {
	tests := []struct {
		name string
		sums string
	}{
		{name: "a go.work.sum short of a line", sums: "example.com/a v1.2.0 h1:x\n"},
		{name: "no go.work.sum"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a go that adds the missing line, as the real one does.
			files := agreeing()
			if tt.sums != "" {
				files["go.work.sum"] = tt.sums
			}
			root := repo(t, files)
			commandtest.OnPath(t, "go", "#!/bin/sh\necho 'example.com/b v0.1.0 h1:y' >>\"$GOWORK.sum\"\necho 'x/lib '\n")

			// Act
			got, err := ExecSelect(root)

			// Assert
			if err == nil || !strings.Contains(err.Error(), "go.work.sum lacks checksums") {
				t.Fatalf("ExecSelect = %v, %v; want the missing sums refused", got, err)
			}
			after, readErr := os.ReadFile(filepath.Join(root, "go.work.sum"))
			if string(after) != tt.sums || (readErr != nil && tt.sums != "") {
				t.Errorf("the checkout's go.work.sum is now %q (%v), want %q", after, readErr, tt.sums)
			}
		})
	}
}

func TestExecSelectSurfacesACopyItCannotMake(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, root string)
		want  string
	}{
		{name: "a go.work.sum that cannot be read", want: "go.work.sum", setup: func(t *testing.T, root string) {
			if err := os.Mkdir(filepath.Join(root, "go.work.sum"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "no place for the copy", want: "make a place for go.work's copy", setup: func(t *testing.T, root string) {
			t.Setenv("TMPDIR", filepath.Join(root, "gone"))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := repo(t, agreeing())
			tt.setup(t, root)

			// Act
			got, err := ExecSelect(root)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ExecSelect = %v, %v; want an error saying %q", got, err, tt.want)
			}
		})
	}
}

func TestExecSelectOfARepositoryWithoutAWorkspaceIsAnError(t *testing.T) {
	if got, err := ExecSelect(t.TempDir()); err == nil {
		t.Fatalf("ExecSelect = %v, want an error", got)
	}
}

func TestExecSelectSurfacesAFailedListing(t *testing.T) {
	// Arrange
	commandtest.OnPath(t, "go", "#!/bin/sh\necho 'missing go.sum entry' >&2\nexit 1\n")

	// Act
	_, err := ExecSelect(repo(t, agreeing()))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "missing go.sum entry") {
		t.Fatalf("ExecSelect = %v, want the listing's own error", err)
	}
}

func TestExecSelectIsHeldToItsLimit(t *testing.T) {
	// Arrange
	commandtest.OnPath(t, "go", commandtest.Hang)
	commandtest.Expire(t, &selectLimit)

	// Act
	_, err := ExecSelect(repo(t, agreeing()))

	// Assert
	commandtest.AssertTimedOut(t, err, "list the workspace's module versions")
}
