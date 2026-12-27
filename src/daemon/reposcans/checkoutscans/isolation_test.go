package checkoutscans

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// isolationBound bounds one run of the isolation check over the few sources
// that name a package, which takes 0.02s (2026-12-27, none naming one). It is
// three times the 1s the check took at a load average of about 100 when it still
// read every source itself (2026-12-23), so starting its few processes on a
// loaded host fits well inside it.
const isolationBound = 3 * time.Second

const isolationCheck = "src/proto/scripts/check-conversation-isolation.sh"

// naming is every one of files under trees whose text holds one of packages,
// with how many it read under each tree. It fails on a file it cannot read, so
// no source passes unread.
func naming(root string, files, trees, packages []string) (found []string, count map[string]int, err error) {
	count = map[string]int{}
	for _, rel := range files {
		i := slices.IndexFunc(trees, func(tree string) bool { return strings.HasPrefix(rel, tree) })
		if i < 0 {
			continue
		}
		src, err := read(root, rel)
		if err != nil {
			return nil, count, err
		}
		count[trees[i]]++
		if slices.ContainsFunc(packages, func(p string) bool { return strings.Contains(src, p) }) {
			found = append(found, rel)
		}
	}
	return found, count, nil
}

// Invariant I7: store.v1 is the half of a stored record that never crosses the
// shim's wire, so no daemon or webapp source imports it. The check itself, and
// the invariant's reasons, are src/proto/scripts/check-conversation-isolation.sh's,
// whose self-test shows it refusing each spelling of the import; every
// generation route runs it, and the proto suite reads the contract alone, so
// this is where a merge gate holds the daemon and the webapp to it.
//
// The thousands of sources are read here, outside the check's bound: how long
// the disk takes to answer for them is the host's doing, and a gate read them
// cold for over 3s on 2026-12-27 with nothing wrong in the tree.
func TestNoDaemonOrWebappSourceImportsTheStoresOwnHalf(t *testing.T) {
	// Arrange
	root, files := realSources(t)
	printed, err := bounded(root, isolationBound, "bash", isolationCheck, "--print-packages")
	if err != nil {
		t.Fatalf("%v\n%s", err, printed)
	}
	packages := strings.Fields(printed)
	if len(packages) == 0 {
		t.Fatal("the check names no package, so no source could be a candidate")
	}
	trees := []string{"src/daemon/", "src/webapp/"}
	candidates, count, err := naming(root, files, trees, packages)
	if err != nil {
		t.Fatal(err)
	}
	for _, tree := range trees {
		if count[tree] == 0 {
			t.Fatalf("the checkout lists no source under %s, so the check would pass over nothing there", tree)
		}
	}

	// Act
	out, err := runCheck(t, root, candidates, isolationBound, "bash", isolationCheck, "--candidates-from")

	// Assert
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestNaming(t *testing.T) {
	root := plant(t, map[string]string{
		"src/daemon/a.go":     "import \"held/v1\"",
		"src/daemon/b.go":     "package b",
		"webapp/c.ts":     "from \"other/v2\"",
		"agent-shim/d.go": "import \"held/v1\"",
	})
	tests := []struct {
		name      string
		files     []string
		want      []string
		wantCount map[string]int
		wantErr   bool
	}{
		{name: "each source naming any package, under the trees alone",
			files: []string{"agent-shim/d.go", "src/daemon/a.go", "src/daemon/b.go", "webapp/c.ts"},
			want:  []string{"src/daemon/a.go", "webapp/c.ts"}, wantCount: map[string]int{"src/daemon/": 2, "webapp/": 1}},
		{name: "no source naming one", files: []string{"src/daemon/b.go"}, wantCount: map[string]int{"src/daemon/": 1}},
		{name: "a source that cannot be read", files: []string{"src/daemon/gone.go"}, wantCount: map[string]int{}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, count, err := naming(root, tt.files, []string{"src/daemon/", "webapp/"}, []string{"held/v1", "other/v2"})

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want an error: %v", err, tt.wantErr)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("found %q, want %q", got, tt.want)
			}
			if !maps.Equal(count, tt.wantCount) {
				t.Errorf("read %v, want %v", count, tt.wantCount)
			}
		})
	}
}

// A generation run by hand checks both invariants: the proto suite alone asks
// for less, on its own command line, so the Makefile's default stays empty.
func TestEveryGenerationRouteStillChecksI7(t *testing.T) {
	// Arrange
	root, _ := realSources(t)

	// Act
	makefile, err := read(root, "src/proto/Makefile")

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(strings.Split(makefile, "\n"), "ISOLATION_FLAGS ?=") {
		t.Fatal("src/proto/Makefile gives ISOLATION_FLAGS a default, so `make go` no longer checks every invariant")
	}
}
