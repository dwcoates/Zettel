package reuse

import (
	"slices"
	"strings"
	"testing"
	"zettel/testrun/internal/confine/confinetest"
)

func TestERTModuleSourcesAreConfigItsModulesAndTheHelpers(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{
		"m/lisp/loader.el":       `(zettel-workspace--load-module "core") (zettel-workspace--load-module "wire")`,
		"m/lisp/core.el":         "",
		"m/lisp/wire.el":         "",
		"m/lisp/unloaded.el":     "",
		"m/lisp/test-helpers.el": `(load (expand-file-name "loader.el")) (load "helper-data.el")`,
		"m/lisp/helper-data.el":  "",
	})

	// Act
	got, err := ERTModuleSources(root, "m/lisp")

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"m/lisp/core.el", "m/lisp/helper-data.el", "m/lisp/loader.el", "m/lisp/test-helpers.el", "m/lisp/wire.el"}
	if !slices.Equal(got, want) {
		t.Fatalf("ERTModuleSources = %q, want %q", got, want)
	}
}

func TestERTModuleSourcesFailures(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"no loader.el", map[string]string{"m/lisp/test-helpers.el": ""}, "read m/lisp/loader.el"},
		{"a module loader.el loads that is missing", map[string]string{"m/lisp/loader.el": `(zettel-workspace--load-module "gone")`, "m/lisp/test-helpers.el": ""}, "loads the module gone"},
		{"no helpers", map[string]string{"m/lisp/loader.el": ""}, "read m/lisp/test-helpers.el"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, tt.files)

			// Act
			_, err := ERTModuleSources(root, "m/lisp")

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestERTFileLoadsFollowsEveryNamedFileThatExistsAndIsNotYetLoaded(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{
		"m/lisp/test-a.el":   `(load "a-data.el") (message "not-a-file.el") (load "a-data.el")`,
		"m/lisp/a-data.el":   `(load "deep.el") (load "test-a.el") (load "core.el")`,
		"m/lisp/deep.el":     "",
		"m/lisp/core.el":     `(load "unloaded.el")`,
		"m/lisp/unloaded.el": "",
	})

	// Act
	got, err := ERTFileLoads(root, "m/lisp", "test-a.el", []string{"m/lisp/core.el"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"m/lisp/a-data.el", "m/lisp/core.el", "m/lisp/deep.el", "m/lisp/test-a.el"}; !slices.Equal(got, want) {
		t.Fatalf("ERTFileLoads = %q, want %q", got, want)
	}
}

func TestERTFileLoadsReadsAFileNameHoweverItsDirectoryIsSpelled(t *testing.T) {
	tests := []struct {
		name, body string
		want       []string
	}{
		{"a bare name", `(load "data.el")`, []string{"m/lisp/data.el", "m/lisp/test-a.el"}},
		{"a name under the suite's directory", `(load (expand-file-name "src/emacs/lisp/data.el" root))`, []string{"m/lisp/data.el", "m/lisp/test-a.el"}},
		{"a name through the parent directory", `(load (expand-file-name "../lisp/data.el" dir))`, []string{"m/lisp/data.el", "m/lisp/test-a.el"}},
		{"a name the suite's directory does not hold", `(load "../emacs/other.el")`, []string{"m/lisp/test-a.el"}},
		{"a sentence that ends in a path", `(message "see src/emacs/lisp/data.el")`, []string{"m/lisp/test-a.el"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, map[string]string{"m/lisp/test-a.el": tt.body, "m/lisp/data.el": "", "m/emacs/other.el": ""})

			// Act
			got, err := ERTFileLoads(root, "m/lisp", "test-a.el", nil)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("ERTFileLoads = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestERTGoTextsNamesTheGeneratedFilesThatExist(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{
		"m/lisp/test-a.el":                              `(read "x/v1/two_words.pb.go" "Two") (read "x/v1/one.pb.go" "One") (should-error (read "x/v1/nope.pb.go")) (read "x/v1/xv1connect/x.connect.go")`,
		"m/lisp/a-data.el":                              `(read "x/v1/one.pb.go" "Other")`,
		"src/proto/gen/go/x/v1/one.pb.go":               "",
		"src/proto/gen/go/x/v1/two_words.pb.go":         "",
		"src/proto/gen/go/x/v1/unnamed.pb.go":           "",
		"src/proto/gen/go/x/v1/xv1connect/x.connect.go": "",
	})

	// Act
	got, err := ERTGoTexts(root, []string{"m/lisp/test-a.el", "m/lisp/a-data.el"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"src/proto/gen/go/x/v1/one.pb.go", "src/proto/gen/go/x/v1/two_words.pb.go", "src/proto/gen/go/x/v1/xv1connect/x.connect.go"}; !slices.Equal(got, want) {
		t.Fatalf("ERTGoTexts = %q, want %q", got, want)
	}
}

func TestERTGoTextsFailures(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"a file that is not there", map[string]string{"m/lisp/other.el": ""}, "read m/lisp/test-a.el"},
		{"a named file that cannot be looked at", map[string]string{"m/lisp/test-a.el": `"x/v1/one.pb.go"`, "src/proto/gen/go/x": "a file where a directory belongs"}, "m/lisp/test-a.el names src/proto/gen/go/x/v1/one.pb.go"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, tt.files)

			// Act
			_, err := ERTGoTexts(root, []string{"m/lisp/test-a.el"})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}
