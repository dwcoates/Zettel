package measure

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
)

// digestName is the file a reader judges the removed tests by.
const digestName = "digest.md"

const (
	// ownShown are the faults of the test's own package shown of each removed
	// test, and usedShown those of the packages it uses. The rest are shared
	// with more of the others, and say less of this one.
	ownShown, usedShown = 7, 3
	// usedShared is how many removed tests may share a fault of another package
	// for it to be shown: past that it is machinery they all run through.
	usedShared = 3
	// namesShown are the tests named of those that catch a fault together.
	namesShown = 5
)

// rank orders faults, by index, by how much each says of a removed test: those
// of its own package first, then those fewer of the others share.
func (x *Matrix) rank(faults []int) {
	used := func(i int) int {
		if x.Faults[i].Pkg == x.Package {
			return 0
		}
		return 1
	}
	slices.SortFunc(faults, func(a, b int) int {
		return cmp.Or(used(a)-used(b), x.share[a]-x.share[b], a-b)
	})
}

// doubt says why nobody saw one kept test catch the fault for sure, "" where
// one was seen to.
func (x *Matrix) doubt(f *FaultResult) string {
	switch {
	case f.Proof == nil:
		return "never caught twice"
	case f.Proof.Test == several:
		how := "failing"
		if f.Proof.Hang {
			how = "hanging"
		}
		return fmt.Sprintf("only by kept tests together, %s: %s", how, x.tests(f.Proof.Together))
	case f.Proof.Weak:
		return fmt.Sprintf("only where the fence refused, by `%s`", x.by(f.Proof))
	}
	return ""
}

// tests names the first few tests, and counts them where there are more.
func (x *Matrix) tests(all []int) string {
	var names []string
	for _, t := range all[:min(namesShown, len(all))] {
		names = append(names, "`"+x.Tests[t].Name+"`")
	}
	if n := len(all) - len(names); n > 0 {
		names = append(names, fmt.Sprintf("and %d more", n))
	}
	return strings.Join(names, ", ")
}

// digest writes what each removed test is about, for whoever judges it. EVERY
// FAULT WHOSE STAND-IN IS IN DOUBT is told of every test it may concern; of the
// rest, the few that set the test apart.
func (x *Matrix) digest(w io.Writer) {
	var gone []int
	for t, r := range x.Tests {
		if !r.Keep {
			gone = append(gone, t)
		}
	}
	slices.SortStableFunc(gone, func(a, b int) int {
		s, t := x.Tests[a], x.Tests[b]
		return cmp.Or(cmp.Compare(s.File, t.File), s.Line-t.Line)
	})
	fmt.Fprintf(w, "# What each removable test is about: %s\n\n", x.Package)
	fmt.Fprintf(w, "Under each test, the caught faults that change something in its run, those shared with the fewest other removable tests first: the number is how many of the %d removable tests share it. After the arrow, a kept test that catches it alone. At most %d faults of this package are shown, and %d of others that at most %d share.\n", len(gone), ownShown, usedShown, usedShared)

	var doubtful []int
	for i := range x.Faults {
		if x.share[i] > 0 && x.doubt(&x.Faults[i]) != "" {
			doubtful = append(doubtful, i)
		}
	}
	slices.SortStableFunc(doubtful, func(a, b int) int { return x.share[b] - x.share[a] })
	number := map[int]int{}
	fmt.Fprintf(w, "\n## Look at first: %d\n\n", len(doubtful))
	if len(doubtful) > 0 {
		fmt.Fprint(w, "Faults no kept test was seen to catch alone for sure. Each test names, by number, all those that change something in its run. One that many share says little of any of them.\n\n")
	}
	for n, i := range doubtful {
		f := &x.Faults[i]
		number[i] = n + 1
		fmt.Fprintf(w, "%d. `%s` in `%s`, shared by %d: %s\n", n+1, f.Key(), f.Func, x.share[i], x.doubt(f))
	}

	file := ""
	for _, t := range gone {
		r := x.Tests[t]
		if r.File != file {
			file = r.File
			fmt.Fprintf(w, "\n## %s\n", file)
		}
		var own, used []int
		doubts := map[int]bool{}
		for _, i := range x.about[t] {
			if n := number[i]; n > 0 {
				doubts[n] = true
			} else if x.Faults[i].Pkg == x.Package {
				own = append(own, i)
			} else {
				used = append(used, i)
			}
		}
		fmt.Fprintf(w, "\n### `%s` (%s:%d, %d lines): %d faults here, %d elsewhere\n\n", r.Name, r.File, r.Line, r.Lines, len(own), len(used))
		if len(doubts) > 0 {
			fmt.Fprintf(w, "- Look at first: %s\n", spans(slices.Sorted(maps.Keys(doubts))))
		}
		used = slices.DeleteFunc(used, func(i int) bool { return x.share[i] > usedShared })
		for _, i := range own[:min(ownShown, len(own))] {
			f := &x.Faults[i]
			fmt.Fprintf(w, "- %d: `%s` in `%s` -> `%s`\n", x.share[i], strings.TrimPrefix(f.Key(), path.Dir(f.File)+"/"), f.Func, x.by(f.Proof))
		}
		for _, i := range used[:min(usedShown, len(used))] {
			f := &x.Faults[i]
			fmt.Fprintf(w, "- %d: `%s` in `%s` -> `%s`\n", x.share[i], f.Key(), f.Func, x.by(f.Proof))
		}
	}
}

// spans spells ascending numbers, each run of three or more as its two ends.
func spans(ns []int) string {
	var out []string
	for i := 0; i < len(ns); {
		j := i
		for j+1 < len(ns) && ns[j+1] == ns[j]+1 {
			j++
		}
		if j-i < 2 {
			j = i
			out = append(out, strconv.Itoa(ns[i]))
		} else {
			out = append(out, fmt.Sprintf("%d-%d", ns[i], ns[j]))
		}
		i = j + 1
	}
	return strings.Join(out, ", ")
}
