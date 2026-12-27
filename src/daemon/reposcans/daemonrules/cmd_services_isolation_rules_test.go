package daemonrules

import (
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"zettel/daemon/reposcans/internal/repofiles"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// coreProtoPackages are the proto packages every auxiliary service stays
// out of (src/proto/AGENTS.md, "An auxiliary service's protos are its own, and
// import no core package"): a change to one of them must never rebuild,
// retest or redeploy a service, and the deploy stamp of a service is its Go
// closure.
var coreProtoPackages = []string{
	"conversation/v1", "frontend/v1", "zettel/v1", "shim/v1",
	"state/v1", "workspace/v1", "repoconfig/v1", "testrun/v1",
}

const coreProtoImportRoot = "zettel/proto/"

// servicesImportRoot is the import path every auxiliary service's packages
// start with.
const servicesImportRoot = "zettel/services/"

// closureLister answers the import paths in the Go closure of the program in
// dir (`go list -deps`), its production files alone.
type closureLister func(dir string) ([]string, error)

// serviceDir is where the auxiliary service named lives, from the daemon's root.
func serviceDir(name string) string { return "../src/services/" + name }

// serviceBinary is the binary name of the service in the directory named.
func serviceBinary(name string) string { return "zettel-" + strings.ReplaceAll(name, "-", "") }

// serviceNames enumerates every service under src/services beside the daemon
// module at root, so a new one is covered without being registered anywhere.
// learn is left out: the knowledge graph service is started by hand and keeps
// none of the contracts a daemon's auxiliary service keeps.
func serviceNames(root string) ([]string, error) {
	dir := filepath.Join(root, "..", "src", "services")
	entries, err := repofiles.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && e.Name() != "learn" {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("no service under %s: the gate would pass vacuously", dir)
	}
	return names, nil
}

// forbiddenToAService reports whether a service's closure may not hold dep: a
// core proto, or anything of the daemon's module.
func forbiddenToAService(dep string) bool {
	if strings.HasPrefix(dep, "zettel/daemon/") {
		return true
	}
	return slices.ContainsFunc(coreProtoPackages, func(core string) bool {
		return dep == coreProtoImportRoot+core || strings.HasPrefix(dep, coreProtoImportRoot+core+"/")
	})
}

// serviceClosureViolations answers every forbidden package in the closure of
// each service, as "<service> imports <package>".
func serviceClosureViolations(root string, list closureLister) ([]string, error) {
	names, err := serviceNames(root)
	if err != nil {
		return nil, err
	}
	var violations []string
	for _, name := range names {
		deps, err := list(serviceDir(name))
		if err != nil {
			return nil, fmt.Errorf("list the closure of %s: %w", name, err)
		}
		for _, dep := range deps {
			if forbiddenToAService(dep) {
				violations = append(violations, fmt.Sprintf("%s imports %s", name, dep))
			}
		}
	}
	return violations, nil
}

// goListDeps lists a program's closure with the Go toolchain, in its own
// directory, named from the daemon module's root. The bound is the listing's measured time (45ms warm,
// 2026-11-27) with generous headroom for a cold build cache.
func goListDeps(root string) closureLister {
	return func(dir string) ([]string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "list", "-deps", "-f", "{{.ImportPath}}", ".")
		cmd.Dir = filepath.Join(root, filepath.FromSlash(dir))
		var said strings.Builder
		cmd.Stderr = &said
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list -deps %s: %w: %s", dir, err, said.String())
		}
		return strings.Fields(string(out)), nil
	}
}

// TestNoServiceImportsTheDaemonOrACoreProtoPackage is the gate: no service's Go
// closure holds a core proto package or a package of the daemon's module, so no
// change to either rebuilds, restamps or redeploys it.
func TestNoServiceImportsTheDaemonOrACoreProtoPackage(t *testing.T) {
	// Arrange
	root := sourcescan.DaemonRoot(t)

	// Act
	violations, err := serviceClosureViolations(root, goListDeps(root))

	// Assert
	if err != nil {
		t.Fatalf("scan the services: %v", err)
	}
	if len(violations) > 0 {
		t.Fatalf("a service's closure reaches the daemon or a core proto package, so a change there would rebuild and redeploy it (move what it needs to src/shared, or translate in the daemon, see src/proto/AGENTS.md):\n%s", strings.Join(violations, "\n"))
	}
}

// daemonServiceImports answers every import of a service's package in the
// production files of the daemon at root and of the shared module it links, as
// "<file> imports <path>". The integration harness is test support, which loads
// the services' fixtures, so it is left out. It reads the sources: listing the
// daemon's closure would also read every module beside it that the daemon
// links.
func daemonServiceImports(root string) ([]string, error) {
	var violations []string
	fset := token.NewFileSet()
	for _, tree := range []string{root, filepath.Join(root, "..", "src", "shared")} {
		err := repofiles.WalkDir(tree, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path != tree && (d.Name() == "reposcans" || d.Name() == "integration" || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			for _, spec := range file.Imports {
				imported, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return err
				}
				if strings.HasPrefix(imported, servicesImportRoot) {
					violations = append(violations, fmt.Sprintf("%s imports %s", filepath.ToSlash(rel), imported))
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(violations)
	return violations, nil
}

// TestDaemonServiceImportsReadsTheDaemonAndTheSharedModule drives the scan
// over fixture checkouts, so it is seen failing and passing.
func TestDaemonServiceImportsReadsTheDaemonAndTheSharedModule(t *testing.T) {
	const linking = "package p\n\nimport _ \"zettel/services/wifi/internal/hotspotdata\"\n"
	tests := []struct {
		name string
		file string
		body string
		want []string
	}{
		{name: "a daemon package linking a service fails", file: "src/daemon/internal/p/p.go", body: linking,
			want: []string{"internal/p/p.go imports zettel/services/wifi/internal/hotspotdata"}},
		{name: "a shared package linking a service fails", file: "src/shared/p/p.go", body: linking,
			want: []string{"../src/shared/p/p.go imports zettel/services/wifi/internal/hotspotdata"}},
		{name: "the integration harness may load a service's fixture", file: "src/daemon/integration/harness/p.go", body: linking},
		{name: "a daemon test file may load a service's fixture", file: "src/daemon/internal/p/p_test.go", body: linking},
		{name: "a daemon package linking the shared module passes", file: "src/daemon/internal/p/p.go",
			body: "package p\n\nimport _ \"zettel/shared/dlog\"\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := fixtureServices(t, "wifi")
			checkout := filepath.Dir(root)
			if err := os.MkdirAll(filepath.Join(checkout, "src", "shared"), 0o755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(checkout, filepath.FromSlash(tt.file))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tt.body), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := daemonServiceImports(root)

			// Assert
			if err != nil {
				t.Fatalf("read the imports: %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("violations = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestTheDaemonLinksNoService holds the other direction: the daemon reaches a
// service over its socket and never links its code.
func TestTheDaemonLinksNoService(t *testing.T) {
	// Arrange
	root := sourcescan.DaemonRoot(t)

	// Act
	violations, err := daemonServiceImports(root)

	// Assert
	if err != nil {
		t.Fatalf("read the daemon's imports: %v", err)
	}
	if len(violations) > 0 {
		t.Fatalf("the daemon links a service: reach it over its socket, or move what both need to src/shared:\n%s", strings.Join(violations, "\n"))
	}
}

// fixtureServices makes a checkout holding the named services and answers its
// daemon root.
func fixtureServices(t *testing.T, names ...string) string {
	t.Helper()
	checkout := t.TempDir()
	root := filepath.Join(checkout, "daemon")
	for _, dir := range append([]string{"daemon", "src/services"}, names...) {
		if dir != "daemon" && dir != "src/services" {
			dir = "src/services/" + dir
		}
		if err := os.MkdirAll(filepath.Join(checkout, filepath.FromSlash(dir)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestServiceIsolationGateWatchedToFailAndPass drives the gate over fixture
// services and closure answers, so the gate is seen failing on a forbidden
// package, passing without one, covering a service nobody registered, and
// refusing to pass vacuously.
func TestServiceIsolationGateWatchedToFailAndPass(t *testing.T) {
	closures := func(m map[string][]string) closureLister {
		return func(dir string) ([]string, error) { return m[dir], nil }
	}
	tests := []struct {
		name     string
		services []string
		deps     map[string][]string
		want     []string
		wantErr  bool
	}{
		{
			name:     "a closure with its own proto and a shared package passes",
			services: []string{"svc"},
			deps:     map[string][]string{"../src/services/svc": {"zettel/proto/persistentwifi/v1", "zettel/shared/dlog", "net/http"}},
		},
		{
			name:     "the knowledge graph service is not scanned",
			services: []string{"learn", "svc"},
			deps:     map[string][]string{"../src/services/learn": {"zettel/proto/zettel/v1"}},
		},
		{
			name:     "a core package in the closure fails",
			services: []string{"svc"},
			deps:     map[string][]string{"../src/services/svc": {"zettel/proto/zettel/v1", "net/http"}},
			want:     []string{"svc imports zettel/proto/zettel/v1"},
		},
		{
			name:     "a connect subpackage of a core package fails",
			services: []string{"svc"},
			deps:     map[string][]string{"../src/services/svc": {"zettel/proto/shim/v1/shimv1connect"}},
			want:     []string{"svc imports zettel/proto/shim/v1/shimv1connect"},
		},
		{
			name:     "a package of the daemon's module fails",
			services: []string{"svc"},
			deps:     map[string][]string{"../src/services/svc": {"zettel/daemon/servicefixture/wsm"}},
			want:     []string{"svc imports zettel/daemon/servicefixture/wsm"},
		},
		{
			name:     "a service nobody registered is covered",
			services: []string{"old", "brand-new"},
			deps:     map[string][]string{"../src/services/brand-new": {"zettel/proto/testrun/v1"}},
			want:     []string{"brand-new imports zettel/proto/testrun/v1"},
		},
		{
			name:    "no service is an error, never a pass",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := fixtureServices(t, tt.services...)

			// Act
			got, err := serviceClosureViolations(root, closures(tt.deps))

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want error %v", err, tt.wantErr)
			}
			if strings.Join(got, "|") != strings.Join(tt.want, "|") {
				t.Fatalf("violations = %v, want %v", got, tt.want)
			}
		})
	}
}
