package unitout

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"zettel/testrun/internal/gotest"
)

// ParseItemLines reads a chunk's item timing lines and insists on exactly one
// for every item the chunk was given. A line that opens with the prefix but
// is not a well-formed timing is an error, never noise: it is the chunk
// breaking its timing contract.
func ParseItemLines(out []byte, want []string) (map[string]float64, error) {
	got := map[string]float64{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if !strings.HasPrefix(line, ItemMarker+" ") {
			continue
		}
		name, secs, err := itemTiming(line)
		if err != nil {
			return nil, err
		}
		if _, dup := got[name]; dup {
			return nil, fmt.Errorf("item %s reported twice", name)
		}
		got[name] = secs
	}
	return got, matchItems(got, want)
}

// itemTiming reads one item timing line: its item and seconds.
func itemTiming(line string) (string, float64, error) {
	fields := strings.Fields(line)
	if len(fields) == 3 {
		if secs, err := strconv.ParseFloat(fields[2], 64); err == nil && secs >= 0 {
			return fields[1], secs, nil
		}
	}
	return "", 0, fmt.Errorf("unreadable item timing %q", line)
}

// matchItems insists the reported items are exactly the wanted ones.
func matchItems(got map[string]float64, want []string) error {
	var missing []string
	for _, w := range want {
		if _, ok := got[w]; !ok {
			missing = append(missing, w)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("no timing reported for %v", missing)
	}
	if len(got) != len(want) {
		return fmt.Errorf("timings reported for %d items, but the chunk ran %d", len(got), len(want))
	}
	return nil
}

// ParseGoTestItems reads `go test -v` output's result tree. A parent's own
// duration includes sequential descendants but excludes time that parallel
// descendants spend paused; max(parent, sum(children)) counts either shape
// without double-counting the sequential one.
func ParseGoTestItems(out []byte, want []string) (map[string]float64, error) {
	nodes := map[string]float64{}
	for line := range strings.SplitSeq(string(out), "\n") {
		m := gotest.ResultLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		secs, err := strconv.ParseFloat(m[3], 64)
		if err != nil {
			return nil, fmt.Errorf("unreadable seconds in %q: %w", line, err)
		}
		nodes[m[2]] = secs
	}
	got := make(map[string]float64, len(want))
	var total func(string) float64
	total = func(name string) float64 {
		children := 0.0
		for child := range nodes {
			if strings.LastIndex(child, "/") == len(name) && strings.HasPrefix(child, name+"/") {
				children += total(child)
			}
		}
		return max(nodes[name], children)
	}
	for _, name := range want {
		if _, ok := nodes[name]; ok {
			got[name] = total(name)
		}
	}
	return got, matchItems(got, want)
}

// ParseVitestItems reads one chunk's items-reporter output: each test file's
// whole cost to its chunk, keyed by its path relative to the package.
func ParseVitestItems(path, dir string, want []string) (map[string]float64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the chunk's per-file costs: %w", err)
	}
	var costs map[string]float64
	if err := json.Unmarshal(data, &costs); err != nil {
		return nil, fmt.Errorf("%s is not an items-reporter file: %w", path, err)
	}
	got := map[string]float64{}
	for file, secs := range costs {
		rel, err := Under(dir, file)
		if err != nil {
			return nil, err
		}
		if secs < 0 {
			return nil, fmt.Errorf("%s has a negative cost %v", rel, secs)
		}
		got[rel] = secs
	}
	return got, matchItems(got, want)
}

// Under answers path relative to dir, refusing a path that is not inside it:
// every file a lister reports must belong to the package it listed.
func Under(dir, path string) (string, error) {
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("unitout: %s is not under %s", path, dir)
	}
	return rel, nil
}
