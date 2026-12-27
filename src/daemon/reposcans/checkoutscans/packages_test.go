package checkoutscans

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// unincludedManifests is every requirements.json of files that root's own does
// not include, with how many it does. A testdata manifest is a test's.
func unincludedManifests(root string, files []string) (missing []string, included int, err error) {
	src, err := read(root, "requirements.json")
	if err != nil {
		return nil, 0, err
	}
	var manifest struct {
		Includes []string `json:"includes"`
	}
	if err := json.Unmarshal([]byte(src), &manifest); err != nil {
		return nil, 0, fmt.Errorf("requirements.json: %w", err)
	}
	for _, rel := range files {
		if path.Base(rel) != "requirements.json" || rel == "requirements.json" || inDir(rel, "testdata") {
			continue
		}
		if slices.Contains(manifest.Includes, rel) {
			included++
		} else {
			missing = append(missing, rel)
		}
	}
	return missing, included, nil
}

// A system's requirements.json that the root does not include is one nobody
// installs from. tools/install/test-requirements-manifests.sh holds every included
// manifest to its rules.
func TestEverySystemWithAManifestIsIncluded(t *testing.T) {
	// Arrange
	root, files := realSources(t)

	// Act
	missing, included, err := unincludedManifests(root, files)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if included == 0 {
		t.Fatal("no system's manifest was found; the scan checked nothing")
	}
	if len(missing) > 0 {
		t.Fatalf("requirements.json does not include: %s", strings.Join(missing, ", "))
	}
}

func TestUnincludedManifests(t *testing.T) {
	const includesA = `{"includes": ["a/requirements.json"]}`
	tests := []struct {
		name     string
		files    map[string]string
		missing  []string
		included int
		wantErr  bool
	}{
		{name: "every manifest included", files: map[string]string{"requirements.json": includesA, "a/requirements.json": "{}"}, included: 1},
		{name: "one left out", files: map[string]string{"requirements.json": includesA, "a/requirements.json": "{}", "b/c/requirements.json": "{}"},
			included: 1, missing: []string{"b/c/requirements.json"}},
		{name: "a test's own manifest", files: map[string]string{"requirements.json": includesA, "x/testdata/requirements.json": "{}"}},
		{name: "no root manifest", files: map[string]string{"a/requirements.json": "{}"}, wantErr: true},
		{name: "a root manifest that does not parse", files: map[string]string{"requirements.json": "{"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := plant(t, tt.files)
			files, err := sources(root)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			missing, included, err := unincludedManifests(root, files)

			// Assert
			if (err != nil) != tt.wantErr || !slices.Equal(missing, tt.missing) || included != tt.included {
				t.Fatalf("unincludedManifests = %v, %d, %v; want %v, %d, error %v", missing, included, err, tt.missing, tt.included, tt.wantErr)
			}
		})
	}
}

var (
	nodeStoreList    = regexp.MustCompile(`(?m)^NODE_STORE_PACKAGES=\(([^)]*)\)$`)
	installsByHand   = regexp.MustCompile(`(^|[^-])npm[[:space:]]+(ci|install)`)
	ensureDepsScript = "ensure-deps.sh"
)

// npmInstallFaults is what is wrong with how root's npm packages install for
// their tests: a package with tests tools/lib/lib-node-store.sh does not list, or one
// it lists without, a package that never runs ensure-deps.sh, and one that
// installs by hand (as tree-sitter-tldr once did with `npm ci --silent`). The
// e2e suite's tree is no package of the store's.
func npmInstallFaults(root string, files []string) ([]string, error) {
	src, err := read(root, "tools/lib/lib-node-store.sh")
	if err != nil {
		return nil, err
	}
	m := nodeStoreList.FindStringSubmatch(src)
	if m == nil {
		return nil, fmt.Errorf("tools/lib/lib-node-store.sh no longer lists NODE_STORE_PACKAGES on one line")
	}
	listed := strings.Fields(m[1])
	slices.Sort(listed)
	var tested, faults []string
	for _, rel := range files {
		if path.Base(rel) != "package.json" || strings.HasPrefix(rel, "tests/e2e/") {
			continue
		}
		src, err := read(root, rel)
		if err != nil {
			return nil, err
		}
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if err := json.Unmarshal([]byte(src), &pkg); err != nil {
			return nil, fmt.Errorf("%s: %w", rel, err)
		}
		if pkg.Scripts["test"] == "" {
			continue
		}
		dir := path.Dir(rel)
		tested = append(tested, dir)
		texts := []string{src}
		for _, script := range files {
			if ok, err := path.Match("test-*.sh", path.Base(script)); err != nil {
				return nil, err
			} else if ok && path.Dir(script) == dir {
				text, err := read(root, script)
				if err != nil {
					return nil, err
				}
				texts = append(texts, text)
			}
		}
		if !slices.ContainsFunc(texts, func(s string) bool { return strings.Contains(s, ensureDepsScript) }) {
			faults = append(faults, dir+": never runs "+ensureDepsScript)
		}
		if slices.ContainsFunc(texts, func(s string) bool { return anyLine(installsByHand, s) }) {
			faults = append(faults, dir+": installs by hand")
		}
	}
	slices.Sort(tested)
	if !slices.Equal(tested, listed) {
		faults = append(faults, fmt.Sprintf("NODE_STORE_PACKAGES lists %v, but the npm packages with tests are %v", listed, tested))
	}
	return faults, nil
}

func TestEveryNpmPackageInstallsThroughEnsureDeps(t *testing.T) {
	// Arrange
	root, files := realSources(t)

	// Act
	faults, err := npmInstallFaults(root, files)

	// Assert: NODE_STORE_PACKAGES is not empty, so a scan that found no
	// package differs from it.
	if err != nil {
		t.Fatal(err)
	}
	if len(faults) > 0 {
		t.Fatal(strings.Join(faults, "\n"))
	}
}

func TestNpmInstallFaults(t *testing.T) {
	clean := func() map[string]string {
		return map[string]string{
			"tools/lib/lib-node-store.sh": "x=1\nNODE_STORE_PACKAGES=(web a/b)\n",
			"web/package.json":            `{"scripts": {"test": "vitest", "pretest": "../tools/build/ensure-deps.sh ."}}`,
			"a/b/package.json":            `{"scripts": {"test": "./test-b.sh"}}`,
			"a/b/test-b.sh":               "../../tools/build/ensure-deps.sh .\n",
			"c/package.json":              `{"scripts": {"build": "x"}}`,
			"tests/e2e/x/package.json":    `{"scripts": {"test": "x"}}`,
		}
	}
	tests := []struct {
		name    string
		edit    func(map[string]string)
		want    string
		wantErr bool
	}{
		{name: "the clean tree", edit: func(map[string]string) {}},
		{name: "a package the store does not list", edit: func(f map[string]string) {
			f["d/package.json"] = `{"scripts": {"test": "../tools/build/ensure-deps.sh"}}`
		}, want: "NODE_STORE_PACKAGES lists [a/b web], but the npm packages with tests are [a/b d web]"},
		{name: "a listed package with no tests", edit: func(f map[string]string) { delete(f, "web/package.json") },
			want: "NODE_STORE_PACKAGES lists [a/b web], but the npm packages with tests are [a/b]"},
		{name: "a package that never ensures its deps", edit: func(f map[string]string) { f["a/b/test-b.sh"] = "true\n" }, want: "a/b: never runs ensure-deps.sh"},
		{name: "a package that installs by hand", edit: func(f map[string]string) { f["a/b/test-b.sh"] += "npm ci --silent\n" }, want: "a/b: installs by hand"},
		{name: "no list", edit: func(f map[string]string) { f["tools/lib/lib-node-store.sh"] = "" }, wantErr: true},
		{name: "a package that does not parse", edit: func(f map[string]string) { f["c/package.json"] = "{" }, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			tree := clean()
			tt.edit(tree)
			root := plant(t, tree)
			files, err := sources(root)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			faults, err := npmInstallFaults(root, files)

			// Assert
			if (err != nil) != tt.wantErr || strings.Join(faults, "\n") != tt.want {
				t.Fatalf("npmInstallFaults = %q, %v; want %q, error %v", faults, err, tt.want, tt.wantErr)
			}
		})
	}
}
