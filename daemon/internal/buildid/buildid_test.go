package buildid

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/shared/layout/layouttest"
)

// vectorFile is the cross-language vector Emacs's ERT suite asserts too.
const vectorFile = "../../../proto/vocab/elisp-build.json"

// stagedBuildFile states the entry reference a built webapp's index.html
// carries; tools/build/test-build-frontend.sh holds the build script to it too.
const stagedBuildFile = "../../../proto/vocab/staged-build.json"

// webappEntryNaming is the vocabulary's entry reference to the bundle HASH.
func webappEntryNaming(t *testing.T, hash string) string {
	t.Helper()
	raw, err := os.ReadFile(stagedBuildFile)
	if err != nil {
		t.Fatalf("read %s: %v", stagedBuildFile, err)
	}
	var v struct {
		WebappEntry string `json:"webapp_entry"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("parse %s: %v", stagedBuildFile, err)
	}
	if !strings.Contains(v.WebappEntry, "{hash}") {
		t.Fatalf("%s states the webapp entry %q, which names no {hash}", stagedBuildFile, v.WebappEntry)
	}
	return strings.ReplaceAll(v.WebappEntry, "{hash}", hash)
}

type vector struct {
	Cases []struct {
		Name    string `json:"name"`
		Modules []struct {
			Name    string  `json:"name"`
			Content *string `json:"content"`
		} `json:"modules"`
		Want string `json:"want"`
	} `json:"cases"`
}

func readVector(t *testing.T) vector {
	t.Helper()
	raw, err := os.ReadFile(vectorFile)
	if err != nil {
		t.Fatalf("read %s: %v", vectorFile, err)
	}
	var v vector
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("parse %s: %v", vectorFile, err)
	}
	if len(v.Cases) == 0 {
		t.Fatalf("%s holds no cases", vectorFile)
	}
	return v
}

// writeModuleRoot lays a checkout out on disk: loader.el naming the modules
// in order, and src/emacs/lisp/<module>.el for each module with content.
func writeModuleRoot(t *testing.T, names []string, contents map[string]string) string {
	t.Helper()
	root := t.TempDir()
	layouttest.Write(t, root)
	var config strings.Builder
	config.WriteString(";;; loader.el\n")
	for _, name := range names {
		config.WriteString(`(zettel-workspace--load-module "` + name + `")` + "\n")
	}
	if err := os.MkdirAll(filepath.Join(root, "src", "emacs", "lisp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "emacs", "lisp", "loader.el"), []byte(config.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, content := range contents {
		if err := os.WriteFile(filepath.Join(root, "src", "emacs", "lisp", name+".el"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestElispReproducesTheCrossLanguageVector(t *testing.T) {
	for _, tc := range readVector(t).Cases {
		t.Run(tc.Name, func(t *testing.T) {
			// Arrange
			names := make([]string, 0, len(tc.Modules))
			contents := map[string]string{}
			for _, m := range tc.Modules {
				names = append(names, m.Name)
				if m.Content != nil {
					contents[m.Name] = *m.Content
				}
			}
			if len(names) == 0 {
				// A loader naming nothing is refused by Elisp, so the empty
				// case is held to the pure hash alone.
				if got := ElispOf(nil); got != tc.Want {
					t.Fatalf("ElispOf(nothing) = %s, want %s", got, tc.Want)
				}
				return
			}
			root := writeModuleRoot(t, names, contents)

			// Act
			got, err := Elisp(root)

			// Assert
			if err != nil {
				t.Fatalf("Elisp: %v", err)
			}
			if got != tc.Want {
				t.Fatalf("Elisp = %s, want %s", got, tc.Want)
			}
		})
	}
}

func TestElispModules(t *testing.T) {
	tests := []struct {
		name    string
		config  string
		want    []string
		wantErr string
	}{
		{
			name:   "top-level loader forms in order",
			config: "(zettel-workspace--load-module \"core\")\n;; a comment\n(zettel-workspace--load-module \"status\")\n",
			want:   []string{"core", "status"},
		},
		{
			name:   "a form not at the start of a line is not a load",
			config: "(zettel-workspace--load-module \"core\")\n  (zettel-workspace--load-module \"nested\")\n",
			want:   []string{"core"},
		},
		{
			name:    "a loader naming nothing is refused",
			config:  ";;; loader.el\n",
			wantErr: "loads no module",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			layouttest.Write(t, root)
			if err := os.MkdirAll(filepath.Join(root, "src", "emacs", "lisp"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "src", "emacs", "lisp", "loader.el"), []byte(tc.config), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := ElispModules(root)

			// Assert
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ElispModules error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ElispModules: %v", err)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("ElispModules = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestElispRefusesAMissingLoader(t *testing.T) {
	// Arrange
	root := t.TempDir()
	layouttest.Write(t, root)

	// Act
	_, err := Elisp(root)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "loader.el") {
		t.Fatalf("Elisp error = %v, want one naming loader.el", err)
	}
}

func TestWebapp(t *testing.T) {
	tests := []struct {
		name    string
		index   *string
		want    string
		wantErr string
	}{
		{
			name:  "the entry bundle's hash",
			index: ptr(`<script type="module" crossorigin ` + webappEntryNaming(t, "AbC_12-x") + `></script>`),
			want:  "AbC_12-x",
		},
		{
			name:    "an index naming no entry bundle",
			index:   ptr(`<script src="/assets/vendor-1.js"></script>`),
			wantErr: "names no assets/index-<hash>.js",
		},
		{
			name:    "no index at all",
			wantErr: "read the webapp entry",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dist := t.TempDir()
			if tc.index != nil {
				if err := os.WriteFile(filepath.Join(dist, "index.html"), []byte(*tc.index), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			got, err := Webapp(dist)

			// Assert
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Webapp error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("Webapp = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestShimBundleBuild(t *testing.T) {
	tests := []struct {
		name     string
		bundle   *string
		override string
		want     string
		wantErr  string
	}{
		{name: "the bundle's hash", bundle: ptr("abc"), want: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
		{name: "the bundle wins over the override", bundle: ptr("abc"), override: "fake", want: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
		{name: "no bundle falls to the override", override: "fake", want: "fake"},
		{name: "neither is unresolvable", wantErr: "unresolvable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "main.js")
			if tc.bundle != nil {
				if err := os.WriteFile(path, []byte(*tc.bundle), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			b := NewShimBundle(at(path), tc.override)

			// Act
			got, err := b.Build()

			// Assert
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Build error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("Build = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestAHeldBundleCannotBeReplaced(t *testing.T) {
	// Arrange
	b := NewShimBundle(at(filepath.Join(t.TempDir(), "main.js")), "fake")
	_, _, release, err := b.Hold()
	if err != nil {
		t.Fatalf("Hold: %v", err)
	}

	// Act
	exclusive := b.mu.TryLock()

	// Assert
	if exclusive {
		b.mu.Unlock()
		t.Fatalf("the bundle could be taken exclusively while a spawn held it")
	}
	release()
	if !b.mu.TryLock() {
		t.Fatalf("the bundle stayed held after its release")
	}
	b.mu.Unlock()
}

func TestAFailedHoldHoldsNothing(t *testing.T) {
	// Arrange
	b := NewShimBundle(at(filepath.Join(t.TempDir(), "main.js")), "")

	// Act
	_, _, release, err := b.Hold()
	release()

	// Assert
	if err == nil {
		t.Fatalf("Hold succeeded with no bundle and no override")
	}
	if !b.mu.TryLock() {
		t.Fatalf("a failed hold left the bundle held")
	}
	b.mu.Unlock()
}

func TestReplaceRunsTheInstall(t *testing.T) {
	// Arrange
	b := NewShimBundle(at(filepath.Join(t.TempDir(), "main.js")), "")
	ran := false

	// Act
	err := b.Replace(func() error { ran = true; return nil })

	// Assert
	if err != nil || !ran {
		t.Fatalf("Replace = %v, ran %v; want the install run", err, ran)
	}
}

// at is a bundle installed at one fixed path.
func at(path string) func() string { return func() string { return path } }

func TestAHoldAnswersTheBundleWhereItStandsNow(t *testing.T) {
	// Arrange
	first, second := filepath.Join(t.TempDir(), "main.js"), filepath.Join(t.TempDir(), "main.js")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte(path), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	current := first
	b := NewShimBundle(func() string { return current }, "")
	want, err := File(second)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	current = second
	path, build, release, err := b.Hold()

	// Assert
	if err != nil || path != second || build != want {
		t.Fatalf("Hold = %q %q, %v; want the bundle at %q", path, build, err, second)
	}
	release()
}

func ptr(s string) *string { return &s }
