package suites

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"zettel/testrun/internal/command"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/unitout"
	"zettel/testrun/internal/unitproc"
	"zettel/testrun/roster"
)

func splitScriptUnits(l Layout, s roster.Suite) (Units, error) {
	path, items, err := listHarness(l, s)
	if err != nil {
		return Units{}, err
	}
	return splitScriptUnitsForItems(path, s, items), nil
}

// listHarness answers split harness suite S's script and the groups its
// --list prints: the one listing of a harness's groups, for its units and a
// rerun's existence check (Lister.HarnessGroups) alike.
func listHarness(l Layout, s roster.Suite) (string, []string, error) {
	path, err := executableScriptPath(l, s)
	if err != nil {
		return "", nil, err
	}
	out, err := command.Output(command.Call{
		What: fmt.Sprintf("list %s's harness items", s.Name), Limit: harnessListLimit,
		Dir: filepath.Dir(path), Env: append(append(os.Environ(), unitproc.BashCompat), PinnedEnv()...), Name: path, Args: []string{"--list"},
	})
	if err != nil {
		return "", nil, fmt.Errorf("suites: %w", err)
	}
	items, err := parseScriptList(out)
	if err != nil {
		return "", nil, fmt.Errorf("suites: list %s's harness items: %w", s.Name, err)
	}
	return path, items, nil
}

func splitScriptUnitsForItems(path string, s roster.Suite, items []string) Units {
	chunk := func(id string, selected []string) run.Spec {
		sp := spec(id, s.Name, filepath.Dir(path), []string{path, "--only", strings.Join(selected, ",")})
		sp.Items = func(out []byte) (map[string]float64, error) { return unitout.ParseItemLines(out, selected) }
		// A HARNESS GROUP IS ITS FINEST TEST: each group's time is its item's,
		// and each group's outcome its own.
		sp.Tests = func(out []byte, passed bool) ([]unitout.Test, error) {
			return unitout.ParseHarnessGroups(s.Name, out, selected, passed)
		}
		sp.Stream = func() unitout.Reader { return unitout.NewGroupsReader(s.Name, selected) }
		return sp
	}
	return Units{Splits: []Split{{Group: s.Name, Suite: s.Name, Items: items, MinChunks: s.MinUnits, Chunk: chunk}}}
}

// sourceCheckUnits is a source check's sources, each a batch of its own: one
// sandbox for several would let a source read what only another's key names,
// and one Emacs for several would hide a missing require.
func sourceCheckUnits(l Layout, s roster.Suite) (Units, error) {
	script, sources, err := listHarness(l, s)
	if err != nil {
		return Units{}, err
	}
	chunk := func(id string, selected []string) run.Spec {
		sp := spec(id, s.Name, filepath.Dir(script), []string{script, "--only", strings.Join(selected, ",")})
		sp.Items = func(out []byte) (map[string]float64, error) { return unitout.ParseItemLines(out, selected) }
		sp.Tests = func(out []byte, passed bool) ([]unitout.Test, error) {
			return unitout.ParseSourceCheck(s.Name, out, selected, passed)
		}
		sp.Stream = func() unitout.Reader { return unitout.NewSourcesReader(s.Name, selected) }
		return sp
	}
	splits := batchSplits(s.Name, s.Name, BatchFiles(sources, path.Dir, nil, PooledArea, s.Batching()), chunk, nil)
	for i := range splits {
		// shellcheck, and an Emacs that compiles, run one thread.
		splits[i].OneThread = true
	}
	return Units{Splits: splits}, nil
}

func parseScriptList(out []byte) ([]string, error) {
	var items []string
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		name := strings.TrimSpace(sc.Text())
		if name == "" || strings.ContainsAny(name, " \t,") {
			return nil, fmt.Errorf("invalid item name %q", name)
		}
		if seen[name] {
			return nil, fmt.Errorf("item %q was listed twice", name)
		}
		seen[name] = true
		items = append(items, name)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no items listed")
	}
	return items, nil
}
