package goscans

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// TestRosterwalkIsTheOnlyChildWalk pins that no Go reader anywhere in
// Zettel walks RosterRow.children by hand: a hand-rolled walk is exactly
// how one reader came to miss child workspaces while the others saw them.
func TestRosterwalkIsTheOnlyChildWalk(t *testing.T) {
	// Arrange: the Zettel root, two directories up.
	root := sourcescan.RepoRoot(t)
	if _, err := os.Stat(filepath.Join(root, "daemon", "go.mod")); err != nil {
		t.Fatalf("%s is not the Zettel root: %v", root, err)
	}
	generated := filepath.Join(root, "proto", "gen")
	e2e := filepath.Join(root, "tests", "e2e") + string(filepath.Separator)
	// rosterwalk itself walks the children, and this suite spells the call
	// it looks for.
	self := filepath.Join(root, "proto", "helpers", "go", "rosterwalk")
	scans := reposcansDir(root)
	var offenders []string
	// A refusal's or a status's list of child workspaces is no tree, and
	// reading it is no walk (childGetters).
	lists := childGetters(t, generated)

	// Act.
	err := walkTrees(goTrees(t), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == generated || path == self || path == scans || d.Name() == "node_modules" || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		// The e2e suite reads live rosters, so its tests are readers too; every
		// other _test.go builds rows rather than walking them.
		if !strings.HasSuffix(path, ".go") || (strings.HasSuffix(path, "_test.go") && !strings.HasPrefix(path, e2e)) {
			return nil
		}
		body, err := repofiles.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(body), "GetChildren()") {
			for _, line := range handChildWalks(t, path, body, lists) {
				offenders = append(offenders, fmt.Sprintf("%s:%d", path, line))
			}
		}
		return nil
	})

	// Assert.
	if err != nil {
		t.Fatalf("walk Zettel: %v", err)
	}
	if len(offenders) > 0 {
		t.Fatalf("these files walk RosterRow.children by hand; flatten through rosterwalk instead: %v", offenders)
	}
}

// TestTheStoreAndEveryFakeValidateThroughThisPackage pins the call sites: the
// store's server and every fake store a producer's suite runs against call
// ValidateWriteBatchRequest, and no other Go file restates its rules.
func TestTheStoreAndEveryFakeValidateThroughThisPackage(t *testing.T) {
	// Arrange: the Zettel root, two directories up.
	root := sourcescan.RepoRoot(t)
	callers := []string{
		"agent-shim/shim-store/internal/server/validate.go",
		"agent-shim/claude/shim-sidecar/integration/helpers_test.go",
	}
	// storewrite itself states the rule, and this suite spells it.
	self := filepath.Join(root, "proto", "helpers", "go", "storewrite")
	scans := reposcansDir(root)
	rule := "carries neither entries nor a cursor advance nor an agent locator"

	// Act, Assert: each caller goes through this package.
	for _, rel := range callers {
		body, err := repofiles.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if !strings.Contains(string(body), "storewrite.Validate") {
			t.Errorf("%s does not validate writes through storewrite", rel)
		}
	}
	// Assert: no other file restates the empty-batch rule.
	err := walkTrees(goTrees(t), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == ".git" || path == self || path == scans) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		body, err := repofiles.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(body), rule) {
			t.Errorf("%s restates the store's write validation; call storewrite instead", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk Zettel: %v", err)
	}
}

// TestTestsNameArmsOnlyThroughOneofarm pins the call sites: a test under tests/e2e/
// or daemon/integration/ that reads WhichOneof by hand is a drifted copy of
// Name.
func TestTestsNameArmsOnlyThroughOneofarm(t *testing.T) {
	// Arrange: the Zettel root, two directories up.
	root := sourcescan.RepoRoot(t)
	var offenders []string

	// Act.
	for _, dir := range []string{filepath.Join("tests", "e2e"), filepath.Join("daemon", "integration")} {
		read := 0
		err := repofiles.WalkDir(filepath.Join(root, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, "_test.go") {
				return nil
			}
			read++
			body, err := repofiles.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(body), "WhichOneof(") {
				offenders = append(offenders, path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
		if read == 0 {
			t.Fatalf("%s holds no test; the walk read nothing", dir)
		}
	}

	// Assert.
	if len(offenders) > 0 {
		t.Fatalf("these tests read WhichOneof by hand; read the arm through oneofarm.Field or oneofarm.Name instead: %v", offenders)
	}
}

// TestNoSuiteSpellsTheServingPredicateItself pins that the integration and
// e2e suites wait on a serving session through SessionServes rather than a
// copy of its predicate.
func TestNoSuiteSpellsTheServingPredicateItself(t *testing.T) {
	// Arrange
	// The negated form (a shim DETACHED with the composer open) is a different
	// predicate and is not a copy.
	copy := regexp.MustCompile(`(^|[^!])live\.GetShimAttached\(\) && live\.GetOpen\(\) != nil`)
	var copies []string

	// Act
	// The daemon's integration tree and the e2e suite's, from the module root.
	repo := sourcescan.RepoRoot(t)
	for _, root := range []string{filepath.Join(repo, "daemon", "integration"), filepath.Join(repo, "tests", "e2e")} {
		read := 0
		err := repofiles.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || filepath.Base(path) == "watch.go" || filepath.Base(path) == "sessionserves_test.go" {
				return nil
			}
			read++
			src, err := repofiles.ReadFile(path)
			if err != nil {
				return err
			}
			if copy.Match(src) {
				copies = append(copies, path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
		if read == 0 {
			t.Fatalf("%s holds no Go file; the walk read nothing", root)
		}
	}

	// Assert
	if len(copies) != 0 {
		t.Fatalf("files spell the serving predicate themselves; use harness.SessionServes:\n%s", strings.Join(copies, "\n"))
	}
}

// TestSingletonServicesBindThroughTheSharedHelper pins the extraction of the
// socket binding (agent-shim/logging/go/singletonsocket): no launchd service
// (the store, the sidecar, learn) binds a unix socket by hand, so the
// occupied/stale/non-socket/owner-only rules can never drift between them.
func TestSingletonServicesBindThroughTheSharedHelper(t *testing.T) {
	// Arrange
	root := sourcescan.RepoRoot(t)
	handRolled := regexp.MustCompile(`net\.Listen\("unix"`)
	for _, dir := range []string{"agent-shim/shim-store", "agent-shim/claude/shim-sidecar", "src/services/learn"} {
		scanned := 0
		err := repofiles.WalkDir(filepath.Join(root, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			scanned++

			// Act
			body, err := repofiles.ReadFile(path)
			if err != nil {
				return err
			}

			// Assert
			if handRolled.Match(body) {
				t.Errorf("%s binds a unix socket by hand; bind it through singletonsocket.Listen or ListenReclaiming", path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("scan %s: %v", dir, err)
		}
		if scanned == 0 {
			t.Fatalf("scanned no source files in %s", dir)
		}
	}
}

// TestChildgroupIsTheOnlyRepositorySelectorList pins the call sites: every Go
// file that keeps a child from inheriting a repository selector scrubs
// through zettel/logging/childgroup, and no other file restates the list.
// Three copies once drifted apart (2026-11-16: the git client stripped nine
// variables, the script runner and the test harness seven).
func TestChildgroupIsTheOnlyRepositorySelectorList(t *testing.T) {
	// Arrange: the Zettel root, two directories up.
	root := sourcescan.RepoRoot(t)
	owner := filepath.Join(root, "agent-shim", "logging", "go", "childgroup")
	generated := filepath.Join(root, "proto", "gen")
	scans := reposcansDir(root)
	var offenders []string

	// Act.
	err := walkTrees(goTrees(t), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == owner || path == generated || path == scans || d.Name() == "node_modules" || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		body, err := repofiles.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(body), `"GIT_ALTERNATE_OBJECT_DIRECTORIES"`) {
			offenders = append(offenders, path)
		}
		return nil
	})

	// Assert.
	if err != nil {
		t.Fatalf("walk Zettel: %v", err)
	}
	if len(offenders) > 0 {
		t.Fatalf("these files restate the repository selector list; scrub through childgroup instead: %v", offenders)
	}
}
